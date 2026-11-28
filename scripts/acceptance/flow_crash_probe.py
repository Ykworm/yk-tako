#!/usr/bin/env python3
"""Deterministic process-pause adapter for flow_crash_live.sh.

File protocol with the opt-in Go hook:
  arm creates <control>/armed.json atomically with exactly
  {window,target,output,nonce}, then publishes the same record as arm-ready.json
  for the shell to observe before creating its Flow. The hook writes identity.tmp
  in the control directory and atomically renames it to the absolute output path.
  This adapter waits for complete JSON, validates it, and atomically republishes
  those same bytes to output. It retains <control>/probe.json so abort can resume
  a process even after a successful arm has removed armed.json and arm-ready.json.
  After proving the exact process runnable, abort writes release-<nonce>.json;
  removing those arm files only acknowledges the identity and never releases the
  Go hook.

Only SIGCONT is ever sent. Linux uses a pidfd when available; Darwin rechecks
PID+processStart immediately before SIGCONT (there is no atomic pidfd equivalent).
No environment files, credentials, process arguments, or identity bodies are
printed.
"""

from __future__ import annotations

import argparse
import errno
import fcntl
import json
import os
import re
import secrets
import signal
import stat
import subprocess
import sys
import time
from contextlib import contextmanager
from typing import Any, Iterator


DEFAULT_CONTROL = "/tmp/tako-flow92-crash-control"
MAX_JSON_BYTES = 1024 * 1024
MAX_PID = 2147483647
WINDOW_TARGETS = {
    "launcher_before_release": "launcher",
    "committed_before_release": "launcher",
    "released_before_exec": "launcher",
    "root_ready": "driver",
    "host_running": "host",
    "driver_running": "driver",
    "agent_running": "agent",
    "post_model_spool": "agent",
}
ROLES = ("launcher", "host", "driver", "agent", "engine")
ARM_FIELDS = {"window", "target", "flowId", "output", "nonce"}
IDENTITY_FIELDS = {
    "role", "flowId", "pid", "processStart", "pgid", "executionId", "ownerPid",
    "ownerProcessStart", "releasedAt", "rootCgroup", "spoolPath", "nonce",
}
IDENTITY_REQUIRED = {"role", "flowId", "pid", "processStart"}
NONCE_RE = re.compile(r"^[0-9a-f]{32}$")
FLOW_ID_RE = re.compile(r"^[A-Za-z0-9_-]{1,128}$")


class ProbeError(Exception):
    pass


class Interrupted(Exception):
    def __init__(self, signum: int):
        self.signum = signum


class IncompleteJSON(Exception):
    pass


def _term(signum: int, _frame: Any) -> None:
    raise Interrupted(signum)


def _positive_timeout(value: str) -> float:
    try:
        result = float(value)
    except ValueError as exc:
        raise argparse.ArgumentTypeError("timeout must be a positive number") from exc
    if not (0 < result <= 3600):
        raise argparse.ArgumentTypeError("timeout must be in (0, 3600]")
    return result


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Arm, inspect, and resume exact Flow crash-probe processes.",
        epilog=(
            "Control files: armed.json is the Go arm request; arm-ready.json is "
            "the shell's stable arming acknowledgement; probe.json retains the "
            "completed request for abort. The Go hook atomically publishes "
            "identity JSON to --output. The control directory must be owned by "
            "the current user and mode 0700."
        ),
    )
    commands = parser.add_subparsers(dest="command", required=True)

    arm = commands.add_parser("arm", help="arm one window and wait for its identity")
    arm.add_argument("--window", required=True, choices=tuple(WINDOW_TARGETS))
    arm.add_argument("--target", required=True, choices=ROLES)
    arm.add_argument("--flow", required=True, help="exact Flow identity allowed to hit this window")
    arm.add_argument("--output", required=True, help="absolute identity output path")
    arm.add_argument("--control-dir", help="private control directory")
    arm.add_argument("--timeout", type=_positive_timeout, default=120.0)

    for name, help_text in (
        ("assert-dead", "require the exact PID+start identity to disappear"),
        ("assert-alive", "require the exact PID+start identity to still be alive"),
    ):
        command = commands.add_parser(name, help=help_text)
        command.add_argument("--identity", required=True, help="identity JSON file")
        command.add_argument("--timeout", type=_positive_timeout,
                             default=10.0 if name == "assert-dead" else 2.0)

    tree = commands.add_parser("assert-tree-empty", help="require the whole process group or cgroup to be empty")
    tree.add_argument("--identity", required=True, help="identity JSON file")
    tree.add_argument("--timeout", type=_positive_timeout, default=30.0)

    abort = commands.add_parser("abort", help="remove the arm and SIGCONT its exact identity")
    abort.add_argument("--window", required=True, choices=tuple(WINDOW_TARGETS))
    abort.add_argument("--control-dir", help="private control directory")
    abort.add_argument("--timeout", type=_positive_timeout, default=5.0,
                       help="seconds to prove alive or exited after SIGCONT")
    return parser


def _os_error(action: str, exc: OSError) -> ProbeError:
    detail = exc.strerror or "operating-system error"
    return ProbeError(f"{action}: {detail}")


def _check_private_dir(path: str, *, create: bool) -> str:
    path = os.path.abspath(os.path.expanduser(path))
    try:
        info = os.lstat(path)
    except FileNotFoundError:
        if not create:
            raise ProbeError("control directory does not exist")
        try:
            os.mkdir(path, 0o700)
            os.chmod(path, 0o700)
        except FileExistsError:
            pass
        except OSError as exc:
            raise _os_error("create control directory", exc) from exc
        try:
            info = os.lstat(path)
        except OSError as exc:
            raise _os_error("inspect control directory", exc) from exc
    except OSError as exc:
        raise _os_error("inspect control directory", exc) from exc
    if stat.S_ISLNK(info.st_mode) or not stat.S_ISDIR(info.st_mode):
        raise ProbeError("control directory must be a real directory, not a symlink")
    if info.st_uid != os.geteuid():
        raise ProbeError("control directory has the wrong owner")
    if stat.S_IMODE(info.st_mode) != 0o700:
        raise ProbeError("control directory must have mode 0700")
    return path


def _read_regular(path: str, *, limit: int = MAX_JSON_BYTES) -> bytes:
    flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0)
    try:
        fd = os.open(path, flags)
    except FileNotFoundError:
        raise
    except OSError as exc:
        raise _os_error("open control file", exc) from exc
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode):
            raise ProbeError("control file must be a regular file")
        if info.st_uid != os.geteuid() or stat.S_IMODE(info.st_mode) & 0o077:
            raise ProbeError("control file must be private and owned by the current user")
        if info.st_size > limit:
            raise ProbeError("control file exceeds the size limit")
        chunks: list[bytes] = []
        remaining = limit + 1
        while remaining:
            chunk = os.read(fd, min(65536, remaining))
            if not chunk:
                break
            chunks.append(chunk)
            remaining -= len(chunk)
        raw = b"".join(chunks)
        if len(raw) > limit:
            raise ProbeError("control file exceeds the size limit")
        return raw
    except OSError as exc:
        raise _os_error("read control file", exc) from exc
    finally:
        os.close(fd)


def _unique_object(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    result: dict[str, Any] = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON field")
        result[key] = value
    return result


def _reject_constant(_value: str) -> Any:
    raise ValueError("non-finite JSON number")


def _decode_json(raw: bytes) -> Any:
    try:
        return json.loads(raw.decode("utf-8"), object_pairs_hook=_unique_object,
                          parse_constant=_reject_constant)
    except (UnicodeDecodeError, ValueError, json.JSONDecodeError) as exc:
        raise IncompleteJSON("invalid or incomplete JSON") from exc


def _read_json(path: str) -> tuple[dict[str, Any], bytes]:
    raw = _read_regular(path)
    try:
        value = _decode_json(raw)
    except IncompleteJSON as exc:
        raise ProbeError("control file is not complete valid JSON") from exc
    if not isinstance(value, dict):
        raise ProbeError("control file must contain a JSON object")
    return value, raw


def _write_all(fd: int, data: bytes) -> None:
    view = memoryview(data)
    while view:
        written = os.write(fd, view)
        if written <= 0:
            raise OSError(errno.EIO, "short write")
        view = view[written:]


def _fsync_dir(path: str) -> None:
    fd = os.open(path, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0))
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def _atomic_write(path: str, data: bytes) -> None:
    parent = os.path.dirname(path)
    temporary = os.path.join(parent, f".{os.path.basename(path)}.{os.getpid()}.{secrets.token_hex(8)}.tmp")
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0)
    fd: int | None = None
    try:
        fd = os.open(temporary, flags, 0o600)
        os.fchmod(fd, 0o600)
        _write_all(fd, data)
        os.fsync(fd)
        os.close(fd)
        fd = None
        os.replace(temporary, path)
        _fsync_dir(parent)
    except OSError as exc:
        raise _os_error("atomically write control file", exc) from exc
    finally:
        if fd is not None:
            os.close(fd)
        try:
            os.unlink(temporary)
        except FileNotFoundError:
            pass


def _json_bytes(value: dict[str, Any]) -> bytes:
    return (json.dumps(value, ensure_ascii=False, separators=(",", ":")) + "\n").encode("utf-8")


@contextmanager
def _state_guard(control: str, filename: str = "state.lock") -> Iterator[None]:
    path = os.path.join(control, filename)
    flags = os.O_RDWR | os.O_CREAT | getattr(os, "O_NOFOLLOW", 0)
    try:
        fd = os.open(path, flags, 0o600)
    except OSError as exc:
        raise _os_error("open state lock", exc) from exc
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid():
            raise ProbeError("state lock must be a regular file owned by the current user")
        if stat.S_IMODE(info.st_mode) & 0o077:
            raise ProbeError("state lock must be private")
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
        except OSError as exc:
            raise _os_error("acquire state lock", exc) from exc
        yield
    finally:
        try:
            fcntl.flock(fd, fcntl.LOCK_UN)
        finally:
            os.close(fd)


def _control_from_arg(value: str | None) -> str | None:
    if value:
        return os.path.abspath(os.path.expanduser(value))
    return os.environ.get("TAKO_FLOW_CRASH_CONTROL") or None


def _record_control(control: str) -> None:
    registry = _check_private_dir(DEFAULT_CONTROL, create=True)
    with _state_guard(registry, "pointer.lock"):
        _atomic_write(os.path.join(registry, "current.json"),
                      _json_bytes({"controlDir": control}))


def _resolve_control(value: str | None, *, create: bool) -> str:
    selected = _control_from_arg(value)
    if selected:
        return _check_private_dir(selected, create=create)
    registry = _check_private_dir(DEFAULT_CONTROL, create=create)
    pointer = os.path.join(registry, "current.json")
    try:
        value, _ = _read_json(pointer)
    except FileNotFoundError:
        return registry
    if set(value) != {"controlDir"} or not isinstance(value["controlDir"], str):
        raise ProbeError("recorded control-directory pointer is invalid")
    if not os.path.isabs(value["controlDir"]):
        raise ProbeError("recorded control directory must be absolute")
    return _check_private_dir(value["controlDir"], create=create)


def _prepare_output(value: str) -> str:
    if not os.path.isabs(value):
        raise ProbeError("--output must be an absolute path")
    output = os.path.abspath(value)
    if os.path.basename(output) in {"armed.json", "probe.json", "arm.lock", "state.lock",
                                   "identity.tmp", "current.json", "pointer.lock"}:
        raise ProbeError("--output uses a reserved control filename")
    if os.path.basename(output).startswith("release-"):
        raise ProbeError("--output uses the reserved release-marker prefix")
    parent = os.path.realpath(os.path.dirname(output))
    if not os.path.isdir(parent):
        raise ProbeError("--output parent directory does not exist")
    output = os.path.join(parent, os.path.basename(output))
    if os.path.lexists(output):
        raise ProbeError("--output already exists; remove the stale identity before arming")
    return output


def _validate_arm(value: dict[str, Any]) -> dict[str, Any]:
    if set(value) != ARM_FIELDS:
        raise ProbeError("arm record has unexpected fields")
    window = value.get("window")
    target = value.get("target")
    output = value.get("output")
    nonce = value.get("nonce")
    flow_id = value.get("flowId")
    if window not in WINDOW_TARGETS or target not in ROLES:
        raise ProbeError("arm record has an invalid window or target")
    if WINDOW_TARGETS[window] != target:
        raise ProbeError("arm target is not valid for its window")
    if not isinstance(output, str) or not os.path.isabs(output) or "\x00" in output:
        raise ProbeError("arm output must be an absolute path")
    if not isinstance(nonce, str) or not NONCE_RE.fullmatch(nonce):
        raise ProbeError("arm nonce is invalid")
    if not isinstance(flow_id, str) or not FLOW_ID_RE.fullmatch(flow_id):
        raise ProbeError("arm flowId is invalid")
    return value


def _validate_identity(value: dict[str, Any]) -> dict[str, Any]:
    if not IDENTITY_REQUIRED.issubset(value) or not set(value).issubset(IDENTITY_FIELDS):
        raise ProbeError("identity has missing or unexpected fields")
    if value["role"] not in ROLES:
        raise ProbeError("identity role is invalid")
    if not isinstance(value["flowId"], str) or (value["flowId"] and not FLOW_ID_RE.fullmatch(value["flowId"])):
        raise ProbeError("identity flowId is invalid")
    for key in ("pid", "pgid", "ownerPid"):
        if key in value:
            number = value[key]
            if isinstance(number, bool) or not isinstance(number, int):
                raise ProbeError(f"identity {key} is invalid")
            if key == "pid" and not (1 <= number <= MAX_PID):
                raise ProbeError(f"identity {key} is invalid")
            if key != "pid" and not (0 <= number <= MAX_PID):
                raise ProbeError(f"identity {key} is invalid")
    if not isinstance(value["processStart"], str) or not value["processStart"].strip():
        raise ProbeError("identity processStart is empty")
    if len(value["processStart"]) > 256 or "\x00" in value["processStart"]:
        raise ProbeError("identity processStart is invalid")
    for key in IDENTITY_FIELDS - {"role", "pid", "pgid", "ownerPid", "processStart"}:
        if key in value and (not isinstance(value[key], str) or "\x00" in value[key]):
            raise ProbeError(f"identity {key} is invalid")
    return value


def _normalize_start(value: str) -> str:
    if sys.platform.startswith("linux"):
        if not value.isascii() or not value.isdigit():
            raise ProbeError("Linux processStart must be decimal /proc starttime")
        return str(int(value))
    if sys.platform == "darwin":
        return " ".join(value.split())
    raise ProbeError("unsupported platform")


def _ps_field(pid: int, field: str) -> str | None:
    try:
        result = subprocess.run(
            ["ps", "-o", f"{field}=", "-p", str(pid)],
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
            env={"PATH": os.defpath, "LC_ALL": "C"}, timeout=5, check=False,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        raise ProbeError("could not inspect process with ps") from exc
    if result.returncode == 1 and not result.stdout.strip():
        return None
    if result.returncode != 0:
        raise ProbeError("ps could not inspect the process")
    value = " ".join(result.stdout.decode("utf-8", "strict").split())
    return value or None


def _process_identity(pid: int) -> tuple[str, str] | None:
    if pid <= 1 or pid > MAX_PID:
        raise ProbeError("unsafe process PID")
    if sys.platform.startswith("linux"):
        path = f"/proc/{pid}/stat"
        try:
            with open(path, "rb") as handle:
                raw = handle.read(65537)
        except (FileNotFoundError, ProcessLookupError):
            return None
        except OSError as exc:
            raise _os_error("inspect /proc process identity", exc) from exc
        if len(raw) > 65536:
            raise ProbeError("oversized /proc stat record")
        end = raw.rfind(b")")
        if end < 0:
            raise ProbeError("malformed /proc stat record")
        fields = raw[end + 1:].split()
        if len(fields) < 20 or not fields[19].isdigit():
            raise ProbeError("malformed /proc stat starttime")
        return fields[19].decode("ascii"), fields[0].decode("ascii")
    if sys.platform == "darwin":
        start = _ps_field(pid, "lstart")
        if start is None:
            return None
        process_state = _ps_field(pid, "stat") or ""
        return start, process_state[:1]
    raise ProbeError("unsupported platform")


def _identity_state(identity: dict[str, Any]) -> str:
    observed = _process_identity(identity["pid"])
    if observed is None:
        return "missing"
    if observed[0] != _normalize_start(identity["processStart"]):
        return "reused"
    if observed[1] in {"Z", "X"}:
        return "zombie"
    return "alive"


def _load_identity(path: str) -> dict[str, Any]:
    value, _ = _read_json(path)
    return _validate_identity(value)


class ArmLock:
    def __init__(self, control: str, fd: int, nonce: str):
        self.control = control
        self.path = os.path.join(control, "arm.lock")
        self.fd = fd
        self.nonce = nonce

    def release(self) -> None:
        try:
            current, _ = _read_json(self.path)
            held = os.fstat(self.fd)
            try:
                disk = os.lstat(self.path)
            except FileNotFoundError:
                return
            if current.get("nonce") == self.nonce and (held.st_dev, held.st_ino) == (disk.st_dev, disk.st_ino):
                os.unlink(self.path)
        finally:
            os.close(self.fd)
            self.fd = -1


def _acquire_arm_lock(control: str, window: str, output: str) -> ArmLock:
    path = os.path.join(control, "arm.lock")
    for _ in range(5):
        nonce = secrets.token_hex(16)
        flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0)
        try:
            fd = os.open(path, flags, 0o600)
        except FileExistsError:
            try:
                owner, raw = _read_json(path)
            except FileNotFoundError:
                continue
            except ProbeError as exc:
                raise ProbeError("existing arm lock is unreadable; refusing to guess its owner") from exc
            pid = owner.get("pid")
            start = owner.get("processStart")
            if (isinstance(pid, bool) or not isinstance(pid, int) or pid <= 1 or pid > MAX_PID
                    or not isinstance(start, str) or not start.strip()):
                raise ProbeError("existing arm lock has no valid owner identity")
            observed = _process_identity(pid)
            if observed is not None and observed[0] == _normalize_start(start):
                raise ProbeError("another arm is active in this control directory")
            try:
                latest = _read_regular(path)
            except FileNotFoundError:
                continue
            if latest != raw:
                raise ProbeError("arm lock changed while checking stale ownership")
            try:
                os.unlink(path)
            except FileNotFoundError:
                pass
            continue
        except OSError as exc:
            raise _os_error("create exclusive arm lock", exc) from exc
        lock = ArmLock(control, fd, nonce)
        try:
            os.fchmod(fd, 0o600)
            start = _process_identity(os.getpid())
            if start is None:
                raise ProbeError("could not identify the arm process")
            record = {
                "pid": os.getpid(), "processStart": start[0], "nonce": nonce,
                "window": window, "output": output,
            }
            _write_all(fd, _json_bytes(record))
            os.fsync(fd)
            return lock
        except BaseException:
            os.close(fd)
            try:
                os.unlink(path)
            except FileNotFoundError:
                pass
            raise
    raise ProbeError("could not acquire the exclusive arm lock")


def _remove_if_nonce(path: str, nonce: str) -> None:
    try:
        value, _ = _read_json(path)
    except FileNotFoundError:
        return
    if value.get("nonce") != nonce:
        raise ProbeError("control record changed; refusing to remove another probe")
    try:
        os.unlink(path)
    except FileNotFoundError:
        pass


def _run_arm(args: argparse.Namespace) -> int:
    if WINDOW_TARGETS[args.window] != args.target:
        raise ProbeError("--target is not valid for --window")
    control = _resolve_control(args.control_dir, create=True)
    output = _prepare_output(args.output)
    _record_control(control)
    lock: ArmLock | None = None
    nonce = ""
    published = False
    try:
        with _state_guard(control):
            lock = _acquire_arm_lock(control, args.window, output)
            nonce = lock.nonce
            arm = {"window": args.window, "target": args.target, "flowId": args.flow,
                   "output": output, "nonce": nonce}
            encoded = _json_bytes(arm)
            _atomic_write(os.path.join(control, "probe.json"), encoded)
            _atomic_write(os.path.join(control, "armed.json"), encoded)
            _atomic_write(os.path.join(control, "arm-ready.json"), encoded)
        deadline = time.monotonic() + args.timeout
        while True:
            with _state_guard(control):
                try:
                    active, _ = _read_json(os.path.join(control, "armed.json"))
                except FileNotFoundError:
                    raise ProbeError("arm was aborted before an identity arrived")
                if active.get("nonce") != nonce:
                    raise ProbeError("another arm replaced this probe")
            try:
                raw = _read_regular(output)
            except FileNotFoundError:
                raw = b""
            if raw:
                try:
                    value = _decode_json(raw)
                except IncompleteJSON:
                    value = None
                if value is not None:
                    if not isinstance(value, dict):
                        raise ProbeError("identity must be a JSON object")
                    identity = _validate_identity(value)
                    if identity["role"] != args.target:
                        raise ProbeError("identity role does not match the requested target")
                    if args.window != "launcher_before_release" and identity["flowId"] != args.flow:
                        raise ProbeError("identity Flow does not match the requested target")
                    if identity.get("nonce") != nonce:
                        raise ProbeError("identity nonce does not match the active arm")
                    observed = _process_identity(identity["pid"])
                    if observed is None or observed[0] != _normalize_start(identity["processStart"]):
                        raise ProbeError("identity disappeared before the requested pause")
                    if observed[1] not in {"T", "t"}:
                        if time.monotonic() >= deadline:
                            raise ProbeError("identity was published, but the exact process did not pause")
                        time.sleep(0.05)
                        continue
                    with _state_guard(control):
                        try:
                            active, _ = _read_json(os.path.join(control, "armed.json"))
                        except FileNotFoundError:
                            raise ProbeError("arm was aborted before identity publication")
                        if active.get("nonce") != nonce:
                            raise ProbeError("another arm replaced this probe")
                        _atomic_write(output, raw)
                        _remove_if_nonce(os.path.join(control, "armed.json"), nonce)
                        _remove_if_nonce(os.path.join(control, "arm-ready.json"), nonce)
                    published = True
                    print(f"identity published for {args.window}/{args.target}")
                    return 0
            if time.monotonic() >= deadline:
                raise ProbeError("timed out waiting for a complete matching identity")
            time.sleep(0.05)
    finally:
        if lock is not None:
            pending_error = sys.exc_info()[0] is not None
            try:
                with _state_guard(control):
                    if not published:
                        _remove_if_nonce(os.path.join(control, "armed.json"), nonce)
                        _remove_if_nonce(os.path.join(control, "arm-ready.json"), nonce)
                    lock.release()
            except Exception as exc:
                if not pending_error:
                    raise
                print(f"flow-crash-probe: cleanup failed: {exc}", file=sys.stderr)


def _run_assert(args: argparse.Namespace) -> int:
    identity = _load_identity(args.identity)
    deadline = time.monotonic() + args.timeout
    while True:
        state = _identity_state(identity)
        if args.command == "assert-dead" and state in {"missing", "reused"}:
            print(f"exact {identity['role']} identity is dead")
            return 0
        if args.command == "assert-alive" and state == "alive":
            print(f"exact {identity['role']} identity is alive")
            return 0
        if time.monotonic() >= deadline:
            raise ProbeError(f"{args.command} failed for exact {identity['role']} identity")
        time.sleep(0.05)


def _darwin_group_members(pgid: int) -> list[tuple[int, str, str]]:
    try:
        result = subprocess.run(
            ["ps", "-axo", "pid=,pgid=,stat=,lstart="],
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
            env={"PATH": os.defpath, "LC_ALL": "C"}, timeout=10, check=False,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        raise ProbeError("could not enumerate process groups with ps") from exc
    if result.returncode != 0:
        raise ProbeError("ps could not enumerate process groups")
    members = []
    for line in result.stdout.decode("utf-8", "strict").splitlines():
        fields = line.split(None, 5)
        if len(fields) != 6:
            raise ProbeError("malformed ps process-group record")
        pid, member_pgid, process_state = int(fields[0]), int(fields[1]), fields[2]
        if member_pgid == pgid:
            members.append((pid, process_state[:1], " ".join(fields[3:])))
    return members


def _linux_group_members(pgid: int) -> list[tuple[int, str, str]]:
    members = []
    try:
        entries = os.listdir("/proc")
    except OSError as exc:
        raise _os_error("enumerate /proc", exc) from exc
    for entry in entries:
        if not entry.isdigit():
            continue
        pid = int(entry)
        if pid <= 1 or pid > MAX_PID:
            continue
        try:
            with open(f"/proc/{pid}/stat", "rb") as handle:
                raw = handle.read(65537)
        except (FileNotFoundError, ProcessLookupError):
            continue
        except OSError as exc:
            raise _os_error("inspect /proc process group", exc) from exc
        end = raw.rfind(b")")
        fields = raw[end + 1:].split() if end >= 0 else []
        if len(fields) < 20 or not fields[2].isdigit() or not fields[19].isdigit():
            raise ProbeError("malformed /proc process-group record")
        if int(fields[2]) == pgid:
            members.append((pid, fields[0].decode("ascii"), fields[19].decode("ascii")))
    return members


def _cgroup_pids(root: str) -> list[int]:
    root = os.path.realpath(root)
    pending = [root]
    seen = set()
    pids = []
    while pending:
        directory = pending.pop()
        if directory in seen:
            raise ProbeError("cycle in Flow cgroup tree")
        seen.add(directory)
        try:
            with open(os.path.join(directory, "cgroup.procs"), "r", encoding="ascii") as handle:
                for line in handle:
                    value = line.strip()
                    if not value.isdigit():
                        raise ProbeError("malformed cgroup.procs entry")
                    pids.append(int(value))
            for entry in os.listdir(directory):
                child = os.path.join(directory, entry)
                if os.path.isdir(child):
                    pending.append(child)
        except (FileNotFoundError, ProcessLookupError):
            continue
        except OSError as exc:
            raise _os_error("inspect Flow cgroup tree", exc) from exc
    return pids


def _tree_empty(identity: dict[str, Any]) -> bool:
    pgid = identity.get("pgid", 0)
    root = identity.get("rootCgroup", "")
    if sys.platform.startswith("linux") and root:
        if not os.path.isabs(root):
            raise ProbeError("rootCgroup must be absolute")
        members = [(pid, "", "") for pid in _cgroup_pids(root)]
        if not members:
            return True
    elif pgid > 1:
        if sys.platform == "darwin":
            members = _darwin_group_members(pgid)
        elif sys.platform.startswith("linux"):
            members = _linux_group_members(pgid)
        else:
            raise ProbeError("unsupported platform")
    else:
        raise ProbeError("identity has neither a usable PGID nor a Linux rootCgroup")
    for pid, process_state, start in members:
        if pid == identity["pid"]:
            if start and start != _normalize_start(identity["processStart"]):
                raise ProbeError("process-group identity was reused")
            continue
        if process_state in {"Z", "X"}:
            continue
        if sys.platform.startswith("linux") and root:
            observed = _process_identity(pid)
            if observed is not None and observed[1] in {"Z", "X"}:
                continue
        return False
    return True


def _run_assert_tree(args: argparse.Namespace) -> int:
    identity = _load_identity(args.identity)
    deadline = time.monotonic() + args.timeout
    while True:
        if _tree_empty(identity):
            print(f"complete {identity['role']} process tree is empty")
            return 0
        if time.monotonic() >= deadline:
            raise ProbeError(f"process tree for {identity['role']} is not empty")
        time.sleep(0.1)


def _send_cont(identity: dict[str, Any]) -> str:
    pid = identity["pid"]
    if pid == os.getpid():
        raise ProbeError("refusing to signal the probe process itself")
    state = _identity_state(identity)
    if state in {"missing", "reused", "zombie"}:
        return "exited"

    if sys.platform.startswith("linux") and hasattr(os, "pidfd_open") and hasattr(signal, "pidfd_send_signal"):
        try:
            fd = os.pidfd_open(pid)
        except ProcessLookupError:
            return "exited"
        except OSError as exc:
            raise _os_error("open exact process handle", exc) from exc
        try:
            if _identity_state(identity) in {"missing", "reused", "zombie"}:
                return "exited"
            try:
                signal.pidfd_send_signal(fd, signal.SIGCONT, None, 0)
            except ProcessLookupError:
                return "exited"
            except OSError as exc:
                raise _os_error("send SIGCONT", exc) from exc
        finally:
            os.close(fd)
        return "signalled"

    # Darwin has no pidfd. This is the narrowest check available before kill(2).
    if _identity_state(identity) in {"missing", "reused", "zombie"}:
        return "exited"
    try:
        os.kill(pid, signal.SIGCONT)
    except ProcessLookupError:
        return "exited"
    except OSError as exc:
        raise _os_error("send SIGCONT", exc) from exc
    return "signalled"


def _run_abort(args: argparse.Namespace) -> int:
    control = _resolve_control(args.control_dir, create=False)
    with _state_guard(control):
        armed_path = os.path.join(control, "armed.json")
        probe_path = os.path.join(control, "probe.json")
        try:
            record, _ = _read_json(armed_path)
        except FileNotFoundError:
            try:
                record, _ = _read_json(probe_path)
            except FileNotFoundError:
                print("no active arm")
                return 0
            if record.get("window") != args.window:
                print("no active arm for this window")
                return 0
        record = _validate_arm(record)
        if record["window"] != args.window:
            raise ProbeError("active arm belongs to a different window")
        _remove_if_nonce(armed_path, record["nonce"])
        _remove_if_nonce(os.path.join(control, "arm-ready.json"), record["nonce"])

        identity: dict[str, Any] | None = None
        deadline = time.monotonic() + args.timeout
        while True:
            try:
                identity = _load_identity(record["output"])
                break
            except FileNotFoundError:
                if time.monotonic() >= deadline:
                    raise ProbeError("arm removed, but no identity exists to prove release")
                time.sleep(0.05)
        if identity["role"] != record["target"]:
            raise ProbeError("identity role does not match the armed target")
        if record["window"] != "launcher_before_release" and identity["flowId"] != record["flowId"]:
            raise ProbeError("identity Flow does not match the armed target")
        if identity.get("nonce") != record["nonce"]:
            raise ProbeError("identity nonce does not match the armed target")
        # The hook publishes identity immediately before SIGSTOP. Wait until
        # that stop is observable (or the process exits) so abort cannot
        # mistake the pre-stop running state for a completed release.
        deadline = time.monotonic() + args.timeout
        while True:
            state = _identity_state(identity)
            if state in {"missing", "reused", "zombie"}:
                outcome = "exited"
                break
            observed = _process_identity(identity["pid"])
            if observed is not None and observed[1] in {"T", "t"}:
                outcome = _send_cont(identity)
                break
            if time.monotonic() >= deadline:
                raise ProbeError("identity was published, but the exact process did not pause")
            time.sleep(0.05)
        if outcome == "signalled":
            deadline = time.monotonic() + args.timeout
            while True:
                state = _identity_state(identity)
                if state in {"missing", "reused", "zombie"}:
                    outcome = "exited"
                    break
                if state == "alive":
                    observed = _process_identity(identity["pid"])
                    if observed is not None and observed[1] not in {"T", "t"}:
                        outcome = "alive"
                        break
                # The Go hook publishes identity immediately before SIGSTOP.
                # Repeat SIGCONT for the same identity to cover an abort that
                # wins that tiny publish-before-stop race.
                _send_cont(identity)
                if time.monotonic() >= deadline:
                    raise ProbeError("SIGCONT sent, but the exact process is still stopped")
                time.sleep(0.05)
        if outcome == "alive":
            _atomic_write(os.path.join(control, f"release-{record['nonce']}.json"),
                          _json_bytes({"nonce": record["nonce"]}))
        _remove_if_nonce(probe_path, record["nonce"])
        print(f"abort proved exact {identity['role']} process {outcome}")
        return 0


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    signal.signal(signal.SIGTERM, _term)
    try:
        if args.command == "arm":
            return _run_arm(args)
        if args.command in {"assert-dead", "assert-alive"}:
            return _run_assert(args)
        if args.command == "assert-tree-empty":
            return _run_assert_tree(args)
        return _run_abort(args)
    except Interrupted as exc:
        print("flow-crash-probe: interrupted", file=sys.stderr)
        return 128 + exc.signum
    except KeyboardInterrupt:
        print("flow-crash-probe: interrupted", file=sys.stderr)
        return 130
    except ProbeError as exc:
        print(f"flow-crash-probe: {exc}", file=sys.stderr)
        return 1
    except OSError as exc:
        print(f"flow-crash-probe: {_os_error('operation', exc)}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
