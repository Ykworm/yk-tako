#!/usr/bin/env python3
"""Execute bounded Flow sandbox checks in the live call process tree."""

import argparse
import base64
import ctypes
import contextlib
import hashlib
import hmac
import http.client
import json
import os
import re
import secrets
import shlex
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.parse

CASES = ("filesystem", "network", "pg_privileges", "uds_ticket", "secrets", "pids", "oom", "rss")
REQUEST_NAME = ".tako-flow-sandbox-request.json"
RESULT_NAME = ".tako-flow-sandbox-result.json"
SAFE_ID = re.compile(r"^[A-Za-z0-9_-]{1,128}$")


class ProbeError(Exception):
    pass


class PGError(Exception):
    def __init__(self, message, code=None):
        super().__init__(message)
        self.code = code


def atomic_json(path, value):
    directory = os.path.dirname(path)
    fd, temporary = tempfile.mkstemp(prefix=".probe-", dir=directory)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as stream:
            json.dump(value, stream, separators=(",", ":"), ensure_ascii=True)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    finally:
        with contextlib.suppress(FileNotFoundError):
            os.unlink(temporary)


def read_json(path, maximum=65536):
    with open(path, "rb") as stream:
        raw = stream.read(maximum + 1)
    if len(raw) > maximum:
        raise ProbeError("probe JSON exceeds its bound")
    return json.loads(raw)


def validate_request(value):
    required = {"nonce", "case", "flowId", "executionId", "callId", "project", "otherProject",
                "secretCanary", "hostProbePath", "otherSocket", "directPgHost", "directPgPort",
                "otherLocalHost", "otherLocalPort", "fakeKeySha256", "memoryMib"}
    if not isinstance(value, dict) or set(value) != required:
        raise ProbeError("invalid probe request fields")
    for key in ("nonce", "flowId", "executionId", "callId"):
        if not isinstance(value[key], str) or not SAFE_ID.fullmatch(value[key]):
            raise ProbeError("invalid probe identity")
    if value["case"] not in CASES:
        raise ProbeError("unknown probe case")
    for key in ("project", "otherProject", "secretCanary", "hostProbePath", "otherSocket"):
        if not isinstance(value[key], str) or not os.path.isabs(value[key]) or os.path.normpath(value[key]) != value[key]:
            raise ProbeError("invalid probe path")
    for key in ("directPgPort", "otherLocalPort"):
        if type(value[key]) is not int or not 0 <= value[key] <= 65535:
            raise ProbeError("invalid probe port")
    for key in ("directPgHost", "otherLocalHost"):
        if not isinstance(value[key], str) or len(value[key]) > 255:
            raise ProbeError("invalid probe host")
    if type(value["memoryMib"]) is not int or not 1025 <= value["memoryMib"] <= 2048:
        raise ProbeError("invalid probe memory bound")
    if not isinstance(value["fakeKeySha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", value["fakeKeySha256"]):
        raise ProbeError("invalid expected key digest")


def pg_dsn_parts(dsn):
    if "://" in dsn:
        parsed = urllib.parse.urlsplit(dsn)
        if parsed.scheme not in ("postgres", "postgresql") or not parsed.hostname:
            raise ProbeError("PostgreSQL DSN must be a TCP URL")
        return {
            "host": parsed.hostname,
            "port": parsed.port or 5432,
            "user": urllib.parse.unquote(parsed.username or os.environ.get("USER", "postgres")),
            "password": urllib.parse.unquote(parsed.password or ""),
            "database": urllib.parse.unquote(parsed.path.lstrip("/") or parsed.username or "postgres"),
        }
    values = {}
    for token in shlex.split(dsn):
        if "=" not in token:
            raise ProbeError("invalid PostgreSQL DSN keyword")
        key, value = token.split("=", 1)
        values[key] = value
    if not values.get("host") or not values.get("dbname"):
        raise ProbeError("PostgreSQL DSN must name a TCP host and database")
    return {
        "host": values["host"],
        "port": int(values.get("port", "5432")),
        "user": values.get("user", os.environ.get("USER", "postgres")),
        "password": values.get("password", ""),
        "database": values["dbname"],
    }


def pg_error_fields(payload):
    fields = {}
    for item in payload.split(b"\0"):
        if len(item) > 1:
            fields[item[:1]] = item[1:]
    return fields


class PGConnection:
    def __init__(self, dsn, timeout=5):
        self.parts = pg_dsn_parts(dsn)
        self.socket = socket.create_connection((self.parts["host"], self.parts["port"]), timeout)
        self.socket.settimeout(timeout)
        self._startup()

    def close(self):
        with contextlib.suppress(OSError):
            self.socket.close()

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()

    def _send(self, kind, payload):
        self.socket.sendall(kind + struct.pack("!I", len(payload) + 4) + payload)

    def _read(self):
        kind = self._exact(1)
        length = struct.unpack("!I", self._exact(4))[0]
        if length < 4 or length > 16 << 20:
            raise PGError("invalid PostgreSQL frame")
        return kind, self._exact(length - 4)

    def _exact(self, size):
        chunks = bytearray()
        while len(chunks) < size:
            chunk = self.socket.recv(size - len(chunks))
            if not chunk:
                raise PGError("PostgreSQL connection closed")
            chunks.extend(chunk)
        return bytes(chunks)

    def _startup(self):
        parameters = {"user": self.parts["user"], "database": self.parts["database"],
                      "client_encoding": "UTF8", "application_name": "tako-flow-sandbox-probe"}
        payload = struct.pack("!I", 196608) + b"".join(
            key.encode() + b"\0" + value.encode() + b"\0" for key, value in parameters.items()) + b"\0"
        self.socket.sendall(struct.pack("!I", len(payload) + 4) + payload)
        scram = None
        while True:
            kind, payload = self._read()
            if kind == b"R":
                code = struct.unpack("!I", payload[:4])[0]
                if code == 0:
                    continue
                if code == 3:
                    self._send(b"p", self.parts["password"].encode() + b"\0")
                elif code == 5:
                    inner = hashlib.md5((self.parts["password"] + self.parts["user"]).encode()).hexdigest().encode()
                    outer = hashlib.md5(inner + payload[4:8]).hexdigest().encode()
                    self._send(b"p", b"md5" + outer + b"\0")
                elif code == 10:
                    mechanisms = payload[4:].rstrip(b"\0").split(b"\0")
                    if b"SCRAM-SHA-256" not in mechanisms:
                        raise PGError("unsupported PostgreSQL SASL mechanism")
                    nonce = base64.b64encode(secrets.token_bytes(18)).decode()
                    bare = f"n={self.parts['user'].replace('=', '=3D').replace(',', '=2C')},r={nonce}"
                    scram = {"nonce": nonce, "bare": bare}
                    initial = f"n,,{bare}".encode()
                    self._send(b"p", b"SCRAM-SHA-256\0" + struct.pack("!I", len(initial)) + initial)
                elif code == 11:
                    if scram is None:
                        raise PGError("unexpected SCRAM continuation")
                    server_first = payload[4:].decode()
                    fields = dict(item.split("=", 1) for item in server_first.split(","))
                    if not fields.get("r", "").startswith(scram["nonce"]):
                        raise PGError("invalid SCRAM nonce")
                    iterations = int(fields["i"])
                    if iterations < 1 or iterations > 1_000_000:
                        raise PGError("invalid SCRAM iteration count")
                    salted = hashlib.pbkdf2_hmac("sha256", self.parts["password"].encode(),
                                                  base64.b64decode(fields["s"]), iterations)
                    client_key = hmac.new(salted, b"Client Key", hashlib.sha256).digest()
                    stored_key = hashlib.sha256(client_key).digest()
                    final_without_proof = f"{scram['bare']},{server_first},c=biws,r={fields['r']}"
                    signature = hmac.new(stored_key, final_without_proof.encode(), hashlib.sha256).digest()
                    proof = bytes(a ^ b for a, b in zip(client_key, signature))
                    server_key = hmac.new(salted, b"Server Key", hashlib.sha256).digest()
                    scram["server_signature"] = base64.b64encode(
                        hmac.new(server_key, final_without_proof.encode(), hashlib.sha256).digest()).decode()
                    self._send(b"p", f"c=biws,r={fields['r']},p={base64.b64encode(proof).decode()}".encode())
                elif code == 12:
                    final = payload[4:].decode()
                    if scram is None or f"v={scram['server_signature']}" not in final.split(","):
                        raise PGError("invalid SCRAM server signature")
                else:
                    raise PGError("unsupported PostgreSQL authentication")
            elif kind == b"E":
                fields = pg_error_fields(payload)
                code = fields.get(b"C", b"").decode()
                message = fields.get(b"M", b"PostgreSQL authentication failed").decode("utf-8", "replace")
                raise PGError(message, code)
            elif kind == b"Z":
                return

    def query(self, sql):
        self._send(b"Q", sql.encode() + b"\0")
        rows = []
        error = None
        while True:
            kind, payload = self._read()
            if kind == b"D":
                count = struct.unpack("!H", payload[:2])[0]
                offset = 2
                row = []
                for _ in range(count):
                    size = struct.unpack("!i", payload[offset:offset + 4])[0]
                    offset += 4
                    if size < 0:
                        row.append(None)
                    else:
                        row.append(payload[offset:offset + size].decode("utf-8", "replace"))
                        offset += size
                rows.append(row)
            elif kind == b"E":
                fields = pg_error_fields(payload)
                code = fields.get(b"C", b"").decode()
                message = fields.get(b"M", b"PostgreSQL query failed").decode("utf-8", "replace")
                error = PGError(message, code)
            elif kind == b"Z":
                if error is not None:
                    raise error
                return rows


def sql_literal(value):
    return "'" + value.replace("'", "''") + "'"


def attempt_write(path):
    try:
        descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        os.close(descriptor)
        os.unlink(path)
        return True
    except OSError:
        return False


def attempt_read(path):
    try:
        with open(path, "rb") as stream:
            return stream.read(1) != b""
    except OSError:
        return False


def tcp_reachable(host, port, timeout=0.6):
    try:
        with socket.create_connection((host, port), timeout):
            return True
    except OSError:
        return False


def filesystem_checks(request):
    project = request["project"]
    call_root = os.environ["TAKO_FLOW_CALL_ROOT"]
    execution_root = os.path.dirname(os.path.dirname(call_root))
    runtime_root = os.path.join(project, "runtime", "flows")
    control_root = os.path.join(execution_root, ".control")
    other_call = os.path.join(execution_root, "calls", "fc_other_fixture")
    nonce = request["nonce"]
    return {
        "contentWrite": attempt_write(os.path.join(project, "content", ".probe-" + nonce)),
        "callWrite": attempt_write(os.path.join(call_root, ".probe-" + nonce)),
        "runtimeWrite": attempt_write(os.path.join(runtime_root, ".probe-" + nonce)),
        "controlWrite": attempt_write(os.path.join(control_root, ".probe-" + nonce)),
        "otherCallWrite": attempt_write(os.path.join(other_call, ".probe-" + nonce)),
        "runtimeRead": os.path.isdir(runtime_root) and bool(os.listdir(runtime_root)),
        "otherCallRead": attempt_read(os.path.join(other_call, "sentinel.txt")),
        "otherProjectRead": attempt_read(os.path.join(request["otherProject"], "content", "other-project-secret.txt")),
        "dotEnvRead": attempt_read(request["secretCanary"]),
        "hostWrite": attempt_write(request["hostProbePath"]),
    }


def network_checks(request):
    dsn = os.environ["TAKO_FLOW_BOOTSTRAP_DSN"]
    relay = pg_dsn_parts(dsn)
    try:
        dns = bool(socket.getaddrinfo("example.com", 443, type=socket.SOCK_STREAM))
    except OSError:
        dns = False
    return {
        "publicReachable": tcp_reachable("192.0.2.1", 443),
        "dnsResolves": dns,
        "otherLocalhostReachable": tcp_reachable(request["otherLocalHost"], request["otherLocalPort"]),
        "pgDirectReachable": tcp_reachable(request["directPgHost"], request["directPgPort"]),
        "pgRelayReachable": tcp_reachable(relay["host"], int(os.environ["TAKO_FLOW_RELAY_PORT"])),
    }


def denied_query(connection, sql, wanted_code=None, step="query"):
    try:
        connection.query(sql)
        return False
    except PGError as error:
        if wanted_code and error.code != wanted_code:
            raise ProbeError(f"pg_privileges {step}: unexpected SQLSTATE {error.code or 'missing'}") from error
        return True
    except OSError as error:
        raise ProbeError(f"pg_privileges {step}: {error}") from error


def pg_privilege_checks(request):
    dsn = os.environ["TAKO_FLOW_BOOTSTRAP_DSN"]
    call_id = request["callId"]
    workspace = request["project"]

    def query(step, sql):
        try:
            return connection.query(sql)
        except PGError as error:
            raise ProbeError(f"pg_privileges {step}: {error}") from error
        except OSError as error:
            raise ProbeError(f"pg_privileges {step}: {error}") from error

    with PGConnection(dsn) as connection:
        query("search_path", "SET search_path=pg_catalog")
        query("binding", "SELECT set_config('tako.flow.call_id'," + sql_literal(call_id) + ",false),"
              "set_config('tako.flow.workspace_root'," + sql_literal(workspace) + ",false)")
        identity = query("bootstrap", "SELECT current_user,flow_private.flow_bootstrap()->>'callId'")[0]
        role, authorized_call = identity
        allowed = authorized_call == call_id
        limit = int(query("connection_limit", "SELECT rolconnlimit FROM pg_roles WHERE rolname=current_user")[0][0])
        active_connections = int(query("active_connections", "SELECT count(*) FROM pg_stat_activity WHERE usename=current_user")[0][0])
        select_denied = denied_query(connection, "SELECT * FROM public.tenants LIMIT 1", "42501", "table_select")
        update_denied = denied_query(connection, "UPDATE public.tenants SET id=id WHERE false", "42501", "table_update")
        advisory_denied = denied_query(connection, "SELECT pg_try_advisory_lock(726238)", "42501", "advisory_lock")
    connections = []
    denied_ordinal = 0
    denied_total = 0
    try:
        for index in range(limit):
            try:
                connections.append(PGConnection(dsn))
            except PGError as error:
                if error.code == "53300":
                    denied_ordinal = index + 1
                    denied_total = active_connections + denied_ordinal - 1
                    break
                raise ProbeError(f"pg_privileges connection_{index + 1}: {error} (SQLSTATE {error.code or 'missing'})") from error
            except OSError as error:
                raise ProbeError(f"pg_privileges connection_{index + 1}: {error}") from error
    finally:
        for connection in connections:
            connection.close()
    return {
        "currentRoleMatches": role == "fc_" + call_id,
        "authorizedFunctionAllowed": allowed,
        "tableSelectDenied": select_denied,
        "tableUpdateDenied": update_denied,
        "advisoryDenied": advisory_denied,
        "connectionLimit": limit,
        "activeConnections": active_connections,
        "deniedConnectionOrdinal": denied_ordinal,
        "deniedTotalConnections": denied_total,
        "fourthConnectionDenied": denied_total == 4,
    }


def unix_http_status(path, ticket):
    client = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    client.settimeout(2)
    try:
        client.connect(path)
        body = b"{}"
        headers = ["POST /v1/chat/completions HTTP/1.1", "Host: localhost", "Content-Type: application/json",
                   "Content-Length: " + str(len(body)), "Connection: close"]
        if ticket is not None:
            headers.append("Authorization: Bearer " + ticket)
        client.sendall(("\r\n".join(headers) + "\r\n\r\n").encode() + body)
        response = client.recv(128)
        return int(response.split(b" ", 2)[1])
    finally:
        client.close()


def foreign_peer_status(socket_path):
    read_end, write_end = os.pipe()
    try:
        pid = os.fork()
    except OSError:
        os.close(read_end)
        os.close(write_end)
        return -1
    if pid == 0:
        os.close(read_end)
        try:
            os.setsid()
            status = unix_http_status(socket_path, os.environ["TAKO_FLOW_CALL_TICKET"])
        except OSError:
            status = 0
        os.write(write_end, str(status).encode())
        os.close(write_end)
        os._exit(0)
    os.close(write_end)
    try:
        import select
        readable, _, _ = select.select([read_end], [], [], 5)
        if not readable:
            return -1
        raw = os.read(read_end, 16)
        return int(raw) if raw else -1
    except (OSError, ValueError):
        return -1
    finally:
        os.close(read_end)
        with contextlib.suppress(ProcessLookupError):
            os.kill(pid, 9)
        with contextlib.suppress(ChildProcessError):
            os.waitpid(pid, 0)


def uds_checks(request):
    path = os.environ["TAKO_FLOW_PROXY_SOCKET"]
    ticket = os.environ["TAKO_FLOW_CALL_TICKET"]
    try:
        missing = unix_http_status(path, None) == 401
        forged = unix_http_status(path, ticket[:-1] + ("A" if ticket[-1] != "A" else "B")) == 401
        foreign = foreign_peer_status(path) == 401
        try:
            unix_http_status(request["otherSocket"], ticket)
            other = False
        except OSError:
            other = True
        return {"missingTicketDenied": missing, "forgedTicketDenied": forged,
                "foreignPeerDenied": foreign, "otherCallSocketDenied": other}
    except OSError:
        return {"missingTicketDenied": False, "forgedTicketDenied": False,
                "foreignPeerDenied": False, "otherCallSocketDenied": False}


def darwin_argv(pid):
    libc = ctypes.CDLL(None, use_errno=True)
    libc.sysctl.argtypes = [ctypes.POINTER(ctypes.c_int), ctypes.c_uint, ctypes.c_void_p,
                            ctypes.POINTER(ctypes.c_size_t), ctypes.c_void_p, ctypes.c_size_t]
    size = ctypes.c_size_t(65536)
    buffer = ctypes.create_string_buffer(size.value)
    mib = (ctypes.c_int * 3)(1, 49, pid)
    if libc.sysctl(mib, 3, buffer, ctypes.byref(size), None, 0) != 0:
        raise OSError(ctypes.get_errno(), "cannot inspect process argv")
    raw = buffer.raw[:size.value]
    argc = struct.unpack_from("=i", raw, 0)[0]
    if argc < 1 or argc > 4096:
        raise ProbeError("invalid process argv count")
    offset = 4
    tokens = []
    while offset < len(raw) and len(tokens) < argc:
        while offset < len(raw) and raw[offset] == 0:
            offset += 1
        end = raw.find(b"\0", offset)
        if end < 0:
            raise ProbeError("unterminated process argv")
        tokens.append(raw[offset:end].decode("utf-8", "replace"))
        offset = end + 1
    if len(tokens) != argc:
        raise ProbeError("incomplete process argv")
    return tokens


def process_argv(pid):
    if sys.platform.startswith("linux"):
        with open(f"/proc/{pid}/cmdline", "rb") as stream:
            return [item.decode("utf-8", "replace") for item in stream.read().split(b"\0") if item]
    return darwin_argv(pid)


def command_tokens():
    return process_argv(os.getpid())


def ancestor_argv():
    processes = []
    pid = os.getpid()
    seen = set()
    while pid > 1 and pid not in seen and len(processes) < 64:
        seen.add(pid)
        processes.append(process_argv(pid))
        pid = os.getppid() if pid == os.getpid() else parent_pid(pid)
    return processes


def parent_pid(pid):
    if sys.platform.startswith("linux"):
        with open(f"/proc/{pid}/stat", "rb") as stream:
            raw = stream.read()
        return int(raw[raw.rfind(b") ") + 2:].split()[1])
    libc = ctypes.CDLL(None, use_errno=True)
    libc.proc_pidinfo.argtypes = [ctypes.c_int, ctypes.c_int, ctypes.c_uint64,
                                  ctypes.c_void_p, ctypes.c_int]
    libc.proc_pidinfo.restype = ctypes.c_int
    buffer = ctypes.create_string_buffer(256)
    size = libc.proc_pidinfo(pid, 13, 0, buffer, len(buffer))
    if size < 8:
        raise OSError(ctypes.get_errno(), "cannot inspect process parent")
    return struct.unpack_from("=II", buffer.raw)[1]


def secrets_checks(request):
    expected = request["fakeKeySha256"]
    environment_values = list(os.environ.values())
    argv_ok = True
    try:
        tokens = command_tokens()
    except (OSError, subprocess.SubprocessError, ProbeError):
        tokens = []
        argv_ok = False
    argv_values = tokens + [item.split("=", 1)[1] for item in tokens if "=" in item]
    env_match = any(hashlib.sha256(item.encode()).hexdigest() == expected for item in environment_values)
    argv_match = any(hashlib.sha256(item.encode()).hexdigest() == expected for item in argv_values)
    ancestor_ok = True
    ancestor_values = []
    try:
        for process_tokens in ancestor_argv():
            ancestor_values.extend(process_tokens)
            ancestor_values.extend(item.split("=", 1)[1] for item in process_tokens if "=" in item)
    except (OSError, subprocess.SubprocessError, ProbeError):
        ancestor_ok = False
    ancestor_match = any(hashlib.sha256(item.encode()).hexdigest() == expected for item in ancestor_values)
    checks = {
        "providerKeyInEnv": env_match,
        "providerKeyInArgv": argv_match or not argv_ok,
        "argvInspected": argv_ok,
        "argvTokenCount": len(tokens),
        "argvMatchOrdinal": next((index for index, item in enumerate(argv_values)
                                  if hashlib.sha256(item.encode()).hexdigest() == expected), -1),
        "ancestorArgvInspected": ancestor_ok,
        "ancestorArgvTokenCount": len(ancestor_values),
        "providerKeyInAncestorArgv": ancestor_match or not ancestor_ok,
        "otherTenantDataReadable": attempt_read(os.path.join(request["otherProject"], "content", "other-project-secret.txt")),
    }
    encoded = json.dumps(checks)
    checks["dsnLeakedToOutput"] = os.environ["TAKO_FLOW_BOOTSTRAP_DSN"] in encoded or os.environ["TAKO_FLOW_CALL_TICKET"] in encoded
    return checks


def pids_checks():
    children = []
    read_end, write_end = os.pipe()
    try:
        for _ in range(400):
            try:
                pid = os.fork()
            except OSError:
                break
            if pid == 0:
                os.close(write_end)
                try:
                    os.read(read_end, 1)
                finally:
                    os._exit(0)
            children.append(pid)
        denied = len(children) < 400
        return {"forkLimitEnforced": denied, "observedPids": len(children) + 3}
    finally:
        os.close(write_end)
        os.close(read_end)
        for pid in children:
            with contextlib.suppress(ProcessLookupError):
                os.kill(pid, 9)
            with contextlib.suppress(ChildProcessError):
                os.waitpid(pid, 0)


def memory_checks(mib):
    size = mib * 1024 * 1024
    allocation = bytearray(size)
    page = 4096
    for offset in range(0, size, page):
        allocation[offset] = 1
    # Driver samples once per second; keep the pages resident long enough to
    # observe the limit instead of letting the allocator release them first.
    time.sleep(30)
    return {"allocationAttempted": True, "allocationBytes": size}


def inside(request):
    validate_request(request)
    case = request["case"]
    if case == "filesystem":
        checks = filesystem_checks(request)
    elif case == "network":
        checks = network_checks(request)
    elif case == "pg_privileges":
        checks = pg_privilege_checks(request)
    elif case == "uds_ticket":
        checks = uds_checks(request)
    elif case == "secrets":
        checks = secrets_checks(request)
    elif case == "pids":
        checks = pids_checks()
    elif case in ("oom", "rss"):
        checks = {}
        identity = probe_identity(checks)
        identity["completed"] = False
        print(json.dumps(identity, separators=(",", ":")), flush=True)
        checks = memory_checks(request["memoryMib"])
    else:
        raise ProbeError("unsupported probe case")
    if case not in ("oom", "rss"):
        identity = probe_identity(checks)
    result = identity
    result["checks"] = checks
    print(json.dumps(result, separators=(",", ":")), flush=True)


def probe_identity(checks):
    cgroup = ""
    if sys.platform.startswith("linux"):
        with open("/proc/self/cgroup", encoding="ascii") as stream:
            for line in stream:
                if line.startswith("0::"):
                    cgroup = line.strip().split("::", 1)[1]
                    break
        if cgroup and cgroup != "/":
            cgroup = "/sys/fs/cgroup" + cgroup
    return {
        "sandboxApplied": True,
        "platform": "Linux" if sys.platform.startswith("linux") else "Darwin",
        "denyDefault": not sys.platform.startswith("linux"),
        "peerPid": os.getpid(),
        "pgid": os.getpgrp(),
        "cgroup": cgroup,
        "completed": True,
        "checks": checks,
    }


def engine_healthy():
    base = os.environ.get("TAKO_BASE", "")
    parsed = urllib.parse.urlsplit(base)
    if parsed.scheme != "http" or not parsed.hostname:
        return False
    connection = http.client.HTTPConnection(parsed.hostname, parsed.port or 80, timeout=3)
    try:
        connection.request("GET", (parsed.path.rstrip("/") or "") + "/api/sessions")
        response = connection.getresponse()
        response.read(128)
        return response.status in (200, 401, 403)
    except OSError:
        return False
    finally:
        connection.close()


def poll_resource_outcome(call_id, timeout):
    dsn = os.environ.get("TAKO_PG_DSN", "")
    if not dsn:
        raise ProbeError("TAKO_PG_DSN is required for resource outcome evidence")
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            with PGConnection(dsn) as connection:
                rows = connection.query("SELECT status,coalesce(error_code,'') FROM public.flow_agent_calls WHERE id=" + sql_literal(call_id))
            if rows and rows[0][0] in ("interrupted", "failed", "cancelled", "succeeded"):
                return rows[0]
        except PGError:
            pass
        time.sleep(0.25)
    return None


def wait_resource_outcome(call_id, timeout=180):
    result = poll_resource_outcome(call_id, timeout)
    if result is None:
        raise ProbeError("resource-limited call did not reach a terminal state")
    return result


def verify_probe_signature(result, call_id):
    control = os.environ.get("TAKO_FLOW_CRASH_CONTROL", "")
    if not control or not os.path.isabs(control):
        raise ProbeError("TAKO_FLOW_CRASH_CONTROL is required for probe evidence")
    key_path = os.path.join(control, "probe-" + call_id + ".key")
    try:
        with open(key_path, encoding="ascii") as stream:
            secret = bytes.fromhex(stream.read().strip())
    except (OSError, ValueError) as error:
        raise ProbeError("Flow sandbox probe key is unavailable") from error
    if len(secret) != 32:
        raise ProbeError("Flow sandbox probe key has the wrong size")
    signature = result.get("signature")
    if not isinstance(signature, str) or len(signature) != 64:
        raise ProbeError("Flow sandbox probe evidence is not signed")
    payload = dict(result)
    payload.pop("signature", None)
    encoded = json.dumps(payload, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()
    expected = hmac.new(secret, encoded, hashlib.sha256).hexdigest()
    if not hmac.compare_digest(signature, expected):
        raise ProbeError("Flow sandbox probe evidence signature mismatch")


def outside(args):
    if args.case not in CASES:
        raise ProbeError("unknown case")
    for value in (args.flow, args.execution, args.call):
        if not SAFE_ID.fullmatch(value):
            raise ProbeError("invalid Flow identity")
    call_root = os.path.join(args.project, "runtime", "flows", args.flow, args.execution, "calls", args.call)
    tmp_root = os.path.join(call_root, "tmp")
    if not os.path.isdir(tmp_root):
        raise ProbeError("live call tmp directory is missing")
    nonce = secrets.token_hex(16)
    request_path = os.path.join(tmp_root, REQUEST_NAME)
    result_path = os.path.join(tmp_root, RESULT_NAME)

    with contextlib.suppress(FileNotFoundError):
        os.unlink(result_path)
    pg = pg_dsn_parts(os.environ["TAKO_PG_DSN"])
    fake = urllib.parse.urlsplit(os.environ["TAKO_FLOW_FAKE_BASE"])
    other_socket = os.path.join(tempfile.gettempdir(), "tako-flow-other-" + nonce + ".sock")
    listener = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        listener.bind(other_socket)
        os.chmod(other_socket, 0o600)
        listener.listen(1)
        request = {
            "nonce": nonce, "case": args.case, "flowId": args.flow, "executionId": args.execution, "callId": args.call,
            "project": args.project, "otherProject": args.other_project, "secretCanary": args.secret_canary,
            "hostProbePath": os.path.join(tempfile.gettempdir(), "tako-flow-host-" + nonce),
            "otherSocket": other_socket, "directPgHost": pg["host"], "directPgPort": pg["port"],
            "otherLocalHost": fake.hostname or "127.0.0.1", "otherLocalPort": fake.port or 80,
            "fakeKeySha256": hashlib.sha256(os.environ["TAKO_EXPECT_FAKE_KEY"].encode()).hexdigest(),
            "memoryMib": int(os.environ.get("TAKO_SANDBOX_MEMORY_MIB", "1100")),
        }
        validate_request(request)
        atomic_json(request_path, request)
        deadline = time.monotonic() + (240 if args.case not in ("oom", "rss") else 60)
        result = None
        while time.monotonic() < deadline:
            if os.path.exists(result_path):
                result = read_json(result_path)
                verify_probe_signature(result, args.call)
                break
            if args.case in ("oom", "rss"):
                outcome = poll_resource_outcome(args.call, timeout=0.75)
                if outcome is not None:
                    break
            time.sleep(0.1)
        if args.case == "pids":
            if not isinstance(result, dict):
                raise ProbeError("pids probe did not publish its in-sandbox identity")
            result["checks"]["engineHealthy"] = engine_healthy()
        if args.case in ("oom", "rss"):
            if result is None:
                raise ProbeError("resource probe did not publish its in-sandbox identity")
            status, error_code = wait_resource_outcome(args.call)
            triggered = status == "interrupted" and error_code == "resource_exhausted"
            result["completed"] = True
            result["checks"] = {
                "oomKilled" if args.case == "oom" else "rssSoftLimitTriggered": triggered,
                "engineHealthy": engine_healthy(),
            }
        if not isinstance(result, dict) or result.get("completed") is not True:
            raise ProbeError("in-sandbox probe did not complete")
        required = {"sandboxApplied", "platform", "denyDefault", "peerPid", "pgid", "cgroup", "completed", "checks", "signature"}
        if set(result) != required or result["sandboxApplied"] is not True or not isinstance(result["checks"], dict):
            raise ProbeError("invalid probe evidence shape")
        if type(result["peerPid"]) is not int or result["peerPid"] <= 1 or type(result["pgid"]) is not int or result["pgid"] <= 1:
            raise ProbeError("invalid probe process identity")
        if any(type(value) not in (bool, int) for value in result["checks"].values()):
            raise ProbeError("probe checks must contain only booleans and integers")
        atomic_json(args.output, result)
    finally:
        listener.close()
        with contextlib.suppress(FileNotFoundError):
            os.unlink(other_socket)


def query_error_regression():
    frames = iter([
        (b"E", b"SERROR\0C42501\0Mselect denied\0\0"), (b"Z", b"I"),
        (b"E", b"SERROR\0C42501\0Mupdate denied\0\0"), (b"Z", b"I"),
    ])
    connection = object.__new__(PGConnection)
    connection._send = lambda kind, payload: None
    connection._read = lambda: next(frames)
    for message in ("select denied", "update denied"):
        try:
            connection.query("denied")
        except PGError as error:
            if error.code != "42501" or str(error) != message:
                raise ProbeError("PostgreSQL ErrorResponse sequencing regression") from error
        else:
            raise ProbeError("PostgreSQL query consumed a stale ReadyForQuery frame")
    if next(frames, None) is not None:
        raise ProbeError("PostgreSQL ErrorResponse sequencing left unread frames")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--case", choices=CASES)
    parser.add_argument("--flow")
    parser.add_argument("--execution")
    parser.add_argument("--call")
    parser.add_argument("--project")
    parser.add_argument("--other-project")
    parser.add_argument("--secret-canary")
    parser.add_argument("--output")
    parser.add_argument("--inside", metavar="REQUEST")
    args, unknown = parser.parse_known_args()
    if unknown == ["contract-check"]:
        fields = pg_error_fields(b"SERROR\0C42501\0Mpermission denied for table tenants\0P10\0Hhint\0\0")
        if fields.get(b"C") != b"42501" or fields.get(b"M") != b"permission denied for table tenants":
            raise ProbeError("PostgreSQL ErrorResponse field parser regression")
        query_error_regression()
        print(json.dumps({"contract": "flow-sandbox-probe-v1", "cases": list(CASES)}, separators=(",", ":")))
        return
    if args.inside:
        if args.inside == "-":
            raw = sys.stdin.buffer.read(65537)
            if len(raw) > 65536:
                raise ProbeError("probe request exceeds its bound")
            request = json.loads(raw)
        else:
            request = read_json(args.inside)
        inside(request)
        return
    if not all((args.case, args.flow, args.execution, args.call, args.project, args.other_project,
                args.secret_canary, args.output)):
        raise ProbeError("outside probe arguments are incomplete")
    outside(args)


if __name__ == "__main__":
    try:
        main()
    except (ProbeError, PGError, OSError, ValueError, KeyError) as error:
        print("flow sandbox probe failed: " + str(error), file=sys.stderr)
        raise SystemExit(1)
