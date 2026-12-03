#!/usr/bin/env bash
# Cookie 会话（施工包 auth-cookie-session §8.2）的活体验收：真登录、真 cookie jar、真双 tab。
#
# 机器真源的原则不变：散文（19v6-04）、清单（expected.json）、断言器（本脚本 +
# contract_test.go 的字节快闸）三处同一份契约。任何一条不过，退出码非零。
#
# 断言（对应施工包 §8.2 a–e）：
#   a) 登录（cookie jar）→ me → 建团队工作区 → switch-tenant（cookie 路径）→
#      me（tenant 已换）→ logout → me 401
#   b) 同 jar 直接打业务端点 GET /api/workspaces 200——业务端点无 Bearer 也通
#   c) 双 jar 模拟双 tab：cookie 导出第二 jar → 第二 jar 业务端点 200 →
#      第一 jar logout → 第二 jar 401（cookie 罐全局一份，logout 全局失效——
#      正是今天「诊断页自动退出」事故的对症面：会话状态在服务端不在 tab）
#   d) Origin 校验：POST 带异源 Origin → 403 111106；同源 / 无 Origin 放行
#   e) kill -9 引擎 → 重启 → cookie 仍有效（会话行在 PG，多副本/崩溃语义）。
#      要 TAKO_ENGINE_PIDS + TAKO_ENGINE_RESTART（契约同 taskboard_crash.sh：
#      只打隔离实例，RESTART 必须带相同 -pg/-redis/-workspace/密钥）；缺了就跳过并明说
#   f) 既有 Bearer 活体零改动 = assert_contract.py 全量绿——那是独立一条命令
#      （见施工包 §8.3），不在本脚本里重复跑。
#
# 参数（环境变量，不写死本机路径与端口）：
#   TAKO_BASE           引擎地址，默认 http://127.0.0.1:8943
#   TAKO_TEST_EMAIL / TAKO_TEST_PASSWORD
#                       用已有账号登录（如指向开发实例时给开发测试账号）；
#                       缺省则在靶子上现注册一个随机账号（隔离实例友好）
#   TAKO_ENGINE_PIDS / TAKO_ENGINE_RESTART   e) 场景用，见上
#
# 用法（本机跑 shell 活体统一 LC_ALL=C，见 scripts/acceptance/README.md）：
#   LC_ALL=C bash scripts/acceptance/auth_cookie_live.sh
set -uo pipefail

B="${TAKO_BASE:-http://127.0.0.1:8943}"
TMPDIR_COOKIE="$(mktemp -d /tmp/tako-cookie-live.XXXXXX)"
trap 'rm -rf "$TMPDIR_COOKIE"' EXIT

PASS=0
FAIL=0
check() { # check <名> <期望描述> <实际>
  if [ "$2" = "$3" ]; then
    echo "  ok   $1 ($2)"
    PASS=$((PASS + 1))
  else
    echo "  FAIL $1: 期望 $2，实际 $3"
    FAIL=$((FAIL + 1))
  fi
}

code() { # code <method> <path> [curl 附加参数...] → 打印 HTTP 码
  local m="$1" p="$2"; shift 2
  curl -s -o /dev/null -w '%{http_code}' -X "$m" "$B$p" "$@"
}

body() { # body <method> <path> [curl 附加参数...] → 打印响应体
  local m="$1" p="$2"; shift 2
  curl -s -X "$m" "$B$p" "$@"
}

echo "== Cookie 会话活体 @ $B =="

# —— 账号：有给账号就登录，没有就现注册（隔离库上 signup 总可用）——
EMAIL="${TAKO_TEST_EMAIL:-}"
PASSWORD="${TAKO_TEST_PASSWORD:-strong-pass-1}"
if [ -z "$EMAIL" ]; then
  EMAIL="cookie-live-$(date +%s)-$RANDOM@example.com"
  SC=$(code POST /api/auth/signup -H 'Content-Type: application/json' \
    -d "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}")
  check "前置：signup" 201 "$SC"
fi
LC=$(code POST /api/auth/login -H 'Content-Type: application/json' \
  -d "{\"identifier\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" \
  -c "$TMPDIR_COOKIE/jar1.txt")
check "a1 login(cookie jar 落盘)" 200 "$LC"

# Set-Cookie 形状（HttpOnly/Secure/SameSite=Lax/Path=/）——头字节断言（属性序不敏感）。
SETC=$(curl -s -D - -o /dev/null -X POST "$B/api/auth/login" \
  -H 'Content-Type: application/json' \
  -d "{\"identifier\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" | tr -d '\r' | grep -i '^set-cookie:' | head -1)
COOKIE_OK=1
case "$SETC" in *"tako_session="*) ;; *) COOKIE_OK=0 ;; esac
case "$SETC" in *HttpOnly*) ;; *) COOKIE_OK=0 ;; esac
case "$SETC" in *Secure*) ;; *) COOKIE_OK=0 ;; esac
case "$SETC" in *SameSite=Lax*) ;; *) COOKIE_OK=0 ;; esac
case "$SETC" in *"Path=/"*) ;; *) COOKIE_OK=0 ;; esac
check "a1b Set-Cookie 属性(HttpOnly/Secure/Lax/Path=/)" 1 "$COOKIE_OK"

MC=$(code GET /api/auth/me -b "$TMPDIR_COOKIE/jar1.txt")
check "a2 me(cookie)" 200 "$MC"

# 建一个团队工作区（用 cookie 鉴权），拿到第二个 tenantId。
TENANT_ID=$(body POST /api/tenants -b "$TMPDIR_COOKIE/jar1.txt" \
  -H 'Content-Type: application/json' -d '{"name":"cookie-live-team"}' \
  | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["tenant"]["id"])')
[ -n "$TENANT_ID" ] && check "a3 POST /api/tenants(cookie 鉴权)" ok ok || check "a3 POST /api/tenants(cookie 鉴权)" "tenantId" "空"

SWC=$(code POST /api/auth/switch-tenant -b "$TMPDIR_COOKIE/jar1.txt" -c "$TMPDIR_COOKIE/jar1.txt" \
  -H 'Content-Type: application/json' -d "{\"tenantId\":\"$TENANT_ID\"}")
check "a4 switch-tenant(cookie 路径, sid 轮换)" 200 "$SWC"

ME_TENANT=$(body GET /api/auth/me -b "$TMPDIR_COOKIE/jar1.txt" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["tenantId"])')
check "a5 me 的 activeTenant 已换" "$TENANT_ID" "$ME_TENANT"

LO=$(code POST /api/auth/logout -b "$TMPDIR_COOKIE/jar1.txt" -c "$TMPDIR_COOKIE/jar1.txt")
check "a6 logout" 204 "$LO"
MC2=$(code GET /api/auth/me -b "$TMPDIR_COOKIE/jar1.txt")
check "a7 logout 后 me" 401 "$MC2"

# —— b) 业务端点无 Bearer 也通 ——
LC2=$(code POST /api/auth/login -H 'Content-Type: application/json' \
  -d "{\"identifier\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" -c "$TMPDIR_COOKIE/jar1.txt")
check "b0 重新登录" 200 "$LC2"
WC=$(code GET /api/workspaces -b "$TMPDIR_COOKIE/jar1.txt")
check "b1 GET /api/workspaces(cookie, 无 Authorization)" 200 "$WC"

# —— c) 双 jar 模拟双 tab ——
cp "$TMPDIR_COOKIE/jar1.txt" "$TMPDIR_COOKIE/jar2.txt"
WC2=$(code GET /api/workspaces -b "$TMPDIR_COOKIE/jar2.txt")
check "c1 第二 jar(tab) 业务端点" 200 "$WC2"
LO2=$(code POST /api/auth/logout -b "$TMPDIR_COOKIE/jar1.txt")
check "c2 第一 jar logout" 204 "$LO2"
WC3=$(code GET /api/workspaces -b "$TMPDIR_COOKIE/jar2.txt")
check "c3 第二 jar 应 401（服务端会话全局失效）" 401 "$WC3"

# —— d) Origin 校验 ——
OC=$(code POST /api/auth/login -H 'Content-Type: application/json' \
  -H 'Origin: http://evil.example' \
  -d "{\"identifier\":\"$EMAIL\",\"password\":\"$PASSWORD\"}")
check "d1 异源 Origin POST" 403 "$OC"
OB=$(body POST /api/auth/login -H 'Content-Type: application/json' \
  -H 'Origin: http://evil.example' \
  -d "{\"identifier\":\"$EMAIL\",\"password\":\"$PASSWORD\"}")
case "$OB" in
  *'"code":111106'*'"请求来源不被信任"'*) check "d2 403 信封字节 111106" ok ok ;;
  *) check "d2 403 信封字节 111106" '{"code":111106,...}' "$OB" ;;
esac
OC2=$(code POST /api/auth/login -H 'Content-Type: application/json' \
  -H "Origin: $B" \
  -d "{\"identifier\":\"$EMAIL\",\"password\":\"$PASSWORD\"}")
check "d3 同源 Origin 放行" 200 "$OC2"
OC3=$(code POST /api/auth/login -H 'Content-Type: application/json' \
  -d "{\"identifier\":\"$EMAIL\",\"password\":\"$PASSWORD\"}")
check "d4 无 Origin(curl) 放行" 200 "$OC3"

# —— e) kill -9 → 重启 → cookie 仍有效（可选：给 TAKO_ENGINE_PIDS/RESTART 才跑）——
if [ -n "${TAKO_ENGINE_PIDS:-}" ] && [ -n "${TAKO_ENGINE_RESTART:-}" ]; then
  LC3=$(code POST /api/auth/login -H 'Content-Type: application/json' \
    -d "{\"identifier\":\"$EMAIL\",\"password\":\"$PASSWORD\"}" -c "$TMPDIR_COOKIE/jar3.txt")
  check "e0 崩溃前登录" 200 "$LC3"
  for pid in $TAKO_ENGINE_PIDS; do
    kill -9 "$pid" 2>/dev/null
  done
  echo "  … 引擎已 kill -9，重启中"
  nohup sh -c "$TAKO_ENGINE_RESTART" >/dev/null 2>&1 &
  UP=0
  for _ in $(seq 1 60); do
    sleep 2
    PING=$(code GET /api/auth/me 2>/dev/null)
    if [ -n "$PING" ] && [ "$PING" != "000" ]; then UP=1; break; fi
  done
  check "e1 重启后引擎可达" 1 "$UP"
  WC4=$(code GET /api/workspaces -b "$TMPDIR_COOKIE/jar3.txt")
  check "e2 崩溃前 cookie 重启后仍有效（PG 持久化）" 200 "$WC4"
else
  echo "  skip e) kill -9 场景：未给 TAKO_ENGINE_PIDS / TAKO_ENGINE_RESTART（不假装跑过）"
fi

echo "== 结果：$PASS 通过 / $FAIL 失败 =="
[ "$FAIL" -eq 0 ]
