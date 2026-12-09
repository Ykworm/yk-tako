#!/usr/bin/env bash
# 模型配置面（doc/109 第一包 M4／M5／M6）的活体底座：**source 用，不直接执行**。
#
# 复用 memory_live_lib.sh（注册 / 拉帧 / SQL / 等待 / broker 前置），
# 本文件只加底座没有的四件事：
#   1. 缺环境前置：没给 DSN、没有 psql、没有 python3、没有 go、库连不上、扩展装不上 →
#      一律退出码 2 并打印「缺环境，未跑」，**不许打印通过**；
#   2. 起停隔离件：挑空闲端口、起假模型（flow_v2_fake_model.py）、构建并起隔离引擎，
#      收尾只停自己起的进程（不碰别人的实例）；
#   3. 三格 API 的帮手：写一格 / 删一格 / 读视图 / 读生效视图 / 管理员代配；
#   4. 同组织第二位成员的帮手：注册 → 被加进组织 → 切到该组织 → 取 token。
#
# 参数（都走环境变量，不写死本机路径与端口）：
#   TAKO_BASE          引擎地址。**给了就用它、不自起引擎**（预起引擎类）；
#                      不给就自起一台（自起停类，默认端口见下）。
#   TAKO_ENV           取模型密钥与 broker 凭据的 .env（默认 <仓库根>/yk-tako-eino/.env）
#   TAKO_PG_DSN        靶子 PG 库（**必填**；库不存在时脚本自己建一个空的）
#   TAKO_PSQL          psql 路径（默认 psql）
#   TAKO_ENGINE_PORT   自起引擎时的端口（默认 8951；被占就往后找空闲端口，不杀别人的进程）
#   TAKO_FAKE_PORT     假模型端口（默认 8952；被占就往后找）
#   TAKO_FAKE_BASE     已有假模型的地址（给了就不起假模型）
#   TAKO_REDIS_URL     引擎用的 Redis（默认 redis://127.0.0.1:6390/13）
#   TAKO_WORKDIR       脚本自己的临时目录（默认 <仓库根>/tmp/acceptance）
#   TAKO_FAKE_EMBED_DELAY  假模型 embeddings 的延迟秒数（默认 0；给「补算期间」留观察窗）
#   TAKO_FAKE_ECHO_MODEL   1 = 假模型在回答里报出模型名（默认关；现有脚本行为一个字不变）
#
# 纪律：kill 只打本脚本自己起的 PID；不调 /api/dev/reset；不写死端口与路径。
MSL_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck disable=SC1090
source "$(dirname "${BASH_SOURCE[0]}")/memory_live_lib.sh"

MSL_EINO="$MSL_ROOT/yk-tako-eino"
MSL_FAKE="$MSL_ROOT/scripts/acceptance/flow_v2_fake_model.py"
MSL_WORKDIR="${TAKO_WORKDIR:-$MSL_ROOT/tmp/acceptance}"
MSL_REDIS_URL="${TAKO_REDIS_URL:-redis://127.0.0.1:6390/13}"
MSL_SCRATCH=""
MSL_BIN=""
MSL_WS=""
MSL_ELOG=""
MSL_FLOG=""
MSL_ENGINE_PID=""
MSL_FAKE_PID=""
MSL_FAKE2_PID=""
MSL_FAKE_PORT=""
MSL_FAKE2_PORT=""
MSL_ENGINE_PORT=""
MSL_FAKE_KEY="fake-m8-$(date +%s)-$RANDOM"
MSL_GO="${TAKO_GO:-}"

# ===== 缺环境前置 =============================================================

msl_need_cmd(){ # $1=命令 $2=说明
  command -v "$1" >/dev/null 2>&1 || { echo "缺环境，未跑：找不到 $1（$2）" >&2; exit 2; }
}

# msl_go 找 go（不在 PATH 时用 $HOME/sdk/go1.27.0/bin/go）。
msl_go(){
  if [ -n "$MSL_GO" ]; then echo "$MSL_GO"; return; fi
  if command -v go >/dev/null 2>&1; then echo "go"; return; fi
  local cand="$HOME/sdk/go1.27.0/bin/go"
  [ -x "$cand" ] && { echo "$cand"; return; }
  echo "缺环境，未跑：找不到 go（用 TAKO_GO 指一个）" >&2
  exit 2
}

# msl_env_value 从 .env 里读一个键的值（只读，不改进程环境；引号去掉）。
msl_env_value(){ grep "^$1=" "$ENV" 2>/dev/null | head -1 | cut -d= -f2- | tr -d '"' | tr -d "'"; }

# msl_preflight 前置检查：命令、DSN、库、扩展、broker。任一不满足 → 退出码 2。
msl_preflight(){
  msl_need_cmd curl "要发 HTTP 请求"
  msl_need_cmd jq "要读 JSON 响应"
  msl_need_cmd python3 "要起假模型与挑空闲端口"
  [ -n "$PSQL" ] || { echo "缺环境，未跑：没有 psql（用 TAKO_PSQL 指绝对路径）" >&2; exit 2; }
  command -v "$PSQL" >/dev/null 2>&1 || { echo "缺环境，未跑：找不到 psql：$PSQL（用 TAKO_PSQL 指绝对路径）" >&2; exit 2; }
  if [ -z "$DSN" ]; then
    echo "缺环境，未跑：必填参数缺了：TAKO_PG_DSN（隔离 PG 库，别拿开发库当靶子）" >&2
    exit 2
  fi
  # 靶子库：不存在就建一个空的，并装 vector 与 pg_search（少了扩展引擎 fail fast 退出）。
  msl_ensure_db
  # broker 凭据：环境变量优先；没给就从 .env 读（只读这四个键，不改别的）。
  if [ -z "${TAKO_REDPANDA_BROKERS:-}" ]; then
    export TAKO_REDPANDA_BROKERS="$(msl_env_value TAKO_REDPANDA_BROKERS)"
    export TAKO_REDPANDA_USER="$(msl_env_value TAKO_REDPANDA_USER)"
    export TAKO_REDPANDA_PASSWORD="$(msl_env_value TAKO_REDPANDA_PASSWORD)"
    export TAKO_REDPANDA_MECH="$(msl_env_value TAKO_REDPANDA_MECH)"
  fi
  ml_broker_check
}

# msl_ensure_db 靶子库：不存在就建一个空的，并装 vector 与 pg_search 两个扩展。
#
# **每个脚本每次跑都要新库**（施工简报 §0.2）：同一个库上跑着另一个引擎，它会把任务
# 从 ready 抢到 running，把验收打红；老用例还用固定 id 往 memory_items 插数据，复跑撞主键。
msl_ensure_db(){
  local db admin createdb_bin
  db=$(printf '%s' "$DSN" | sed -n 's/.*dbname=\([^ ]*\).*/\1/p')
  if [ -z "$db" ]; then
    echo "缺环境，未跑：TAKO_PG_DSN 里没有 dbname=…（要指一个空的隔离库）" >&2
    exit 2
  fi
  if ! "$PSQL" "$DSN" -tAc 'SELECT 1' >/dev/null 2>&1; then
    createdb_bin="$(dirname "$PSQL")/createdb"
    if [ ! -x "$createdb_bin" ]; then
      echo "缺环境，未跑：库 $db 不存在，且找不到 createdb（$createdb_bin）——自己建个空库再传 DSN" >&2
      exit 2
    fi
    admin=$(printf '%s' "$DSN" | sed 's/dbname=[^ ]*/dbname=postgres/')
    "$createdb_bin" --maintenance-db="$admin" "$db" >/dev/null 2>&1 || {
      echo "缺环境，未跑：建库失败（$db）——自己建个空库再传 DSN" >&2; exit 2; }
    echo "  靶子库已新建：$db"
  fi
  "$PSQL" "$DSN" -c 'CREATE EXTENSION IF NOT EXISTS vector CASCADE;' >/dev/null 2>&1 || {
    echo "缺环境，未跑：vector 扩展装不上（$db）" >&2; exit 2; }
  "$PSQL" "$DSN" -c 'CREATE EXTENSION IF NOT EXISTS pg_search CASCADE;' >/dev/null 2>&1 || {
    echo "缺环境，未跑：pg_search 扩展装不上（$db）——引擎会 fail fast 退出" >&2; exit 2; }
}

# ===== 端口与进程 ============================================================

# msl_free_port 找一个空闲端口（先看有没有人在听，再真绑一次）。不杀别人的进程。
msl_free_port(){
  local p="$1" i cand
  for i in $(seq 0 80); do
    cand=$((p + i))
    if lsof -tiTCP:"$cand" -sTCP:LISTEN >/dev/null 2>&1; then continue; fi
    if python3 -c 'import socket,sys;s=socket.socket();s.bind(("127.0.0.1",int(sys.argv[1])));s.close()' "$cand" 2>/dev/null; then
      echo "$cand"; return 0
    fi
  done
  echo "缺环境，未跑：从 $p 起找不到空闲端口" >&2
  exit 2
}

# msl_scratch 建脚本自己的临时目录（证据目录；全绿时删，红了保留）。
msl_scratch(){
  mkdir -p "$MSL_WORKDIR" || { echo "缺环境，未跑：建不了临时目录 $MSL_WORKDIR" >&2; exit 2; }
  MSL_SCRATCH=$(mktemp -d "$MSL_WORKDIR/m8-XXXXXX") || {
    echo "缺环境，未跑：建不了临时目录" >&2; exit 2; }
  MSL_BIN="$MSL_SCRATCH/yktako"
  MSL_WS="$MSL_SCRATCH/workspace"
  MSL_ELOG="$MSL_SCRATCH/engine.log"
  MSL_FLOG="$MSL_SCRATCH/fake.log"
  mkdir -p "$MSL_WS"
}

# msl_stop 收尾：只停本脚本自己起的进程。
msl_stop(){
  local pid
  for pid in "$MSL_FAKE_PID" "$MSL_FAKE2_PID" "$MSL_ENGINE_PID"; do
    [ -n "$pid" ] || continue
    if kill -0 "$pid" 2>/dev/null; then
      kill -TERM "$pid" 2>/dev/null
      for _ in $(seq 40); do kill -0 "$pid" 2>/dev/null || break; sleep 0.25; done
      kill -9 "$pid" 2>/dev/null
      # 收尸：不在 stdout 上留「Terminated: 15」这种 bash 作业通知（证据输出要干净）
      wait "$pid" 2>/dev/null
    fi
  done
}

# msl_start_fake 起一台假模型。$1=端口 $2=日志 $3=embeddings 延迟秒数（0=不延迟）
# $4=要设的 PID 变量名（默认 MSL_FAKE_PID；第二台用 MSL_FAKE2_PID）。
# 密钥只进环境（environment only），不进 argv、不进日志。
msl_start_fake(){
  local port="$1" log="$2" delay="${3:-0}" pidvar="${4:-MSL_FAKE_PID}" code=""
  (
    export TAKO_FLOW_FAKE_KEY="$MSL_FAKE_KEY"
    export TAKO_FLOW_FAKE_EMBED_DELAY="$delay"
    [ "${TAKO_FLOW_FAKE_ECHO_MODEL:-0}" = "1" ] && export TAKO_FLOW_FAKE_ECHO_MODEL=1
    [ "${TAKO_FLOW_FAKE_LOG_TOOLS:-0}" = "1" ] && export TAKO_FLOW_FAKE_LOG_TOOLS=1
    exec python3 "$MSL_FAKE" --host 127.0.0.1 --port "$port"
  ) >>"$log" 2>&1 &
  eval "$pidvar=\$!"
  for _ in $(seq 40); do
    code=$(curl -sS -m 2 -o /dev/null -w '%{http_code}' -X POST "http://127.0.0.1:$port/v1/chat/completions" \
      -H 'Content-Type: application/json' -d '{"model":"probe","messages":[]}' 2>/dev/null || true)
    [ "$code" = "401" ] && break
    sleep 0.5
  done
  if [ "$code" != "401" ]; then
    echo "缺环境，未跑：假模型 20s 没就绪（端口 $port，日志 $log）" >&2
    tail -20 "$log" >&2 2>/dev/null
    exit 2
  fi
}

# msl_start_engine 构建并起一台隔离引擎。$1=端口。
#
# 环境口径（**只给它需要的**）：
#   - broker 凭据与模型密钥从 $ENV 读（.env）；对话检索强制 pg_search（不碰 ES／Milvus）；
#   - TAKO_MODEL_URL_ALLOW_PRIVATE=on：用户自填的地址要能指向 127.0.0.1 的假模型；
#   - -task-interval=-1s：不抢别人的持久 Task（靶子库独占，但调度循环开着也没意义）。
msl_start_engine(){
  local port="$1" go_bin
  go_bin=$(msl_go)
  ( cd "$MSL_EINO" && "$go_bin" build -o "$MSL_BIN" ./cmd/yktako ) >"$MSL_SCRATCH/build.log" 2>&1 || {
    echo "缺环境，未跑：构建失败（$MSL_SCRATCH/build.log）" >&2
    tail -20 "$MSL_SCRATCH/build.log" >&2 2>/dev/null
    exit 2
  }
  local dsk dbase tmodel brokers ruser rpass rmech key_env
  key_env=$(ml_key_env)
  dsk=$(msl_env_value "$key_env")
  dbase=$(msl_env_value DEEPSEEK_BASE_URL)
  tmodel=$(msl_env_value TAKO_MODEL)
  brokers=$(msl_env_value TAKO_REDPANDA_BROKERS)
  ruser=$(msl_env_value TAKO_REDPANDA_USER)
  rpass=$(msl_env_value TAKO_REDPANDA_PASSWORD)
  rmech=$(msl_env_value TAKO_REDPANDA_MECH)
  (
    cd "$MSL_EINO" || exit 1
    export TAKO_MEMORY_MODE=pipeline
    export TAKO_REDPANDA_BROKERS="$brokers"
    export TAKO_REDPANDA_USER="$ruser"
    export TAKO_REDPANDA_PASSWORD="$rpass"
    export TAKO_REDPANDA_MECH="$rmech"
    export TAKO_MODEL_URL_ALLOW_PRIVATE=on
    export TAKO_DIALOGUE_RETRIEVAL=pg_search
    # 模型密钥按 TAKO_MODEL 厂商前缀给（doc/111 M6）；DEEPSEEK_API_KEY 保留给网络工具旧行为层。
    export "${key_env}=${dsk}"
    export DEEPSEEK_API_KEY="$(msl_env_value DEEPSEEK_API_KEY)"
    export DEEPSEEK_BASE_URL="$dbase"
    # 脚本环境的 TAKO_MODEL 优先（与 ml_signup 的 modelRef 同源）；没给才用 .env 的。
    export TAKO_MODEL="${TAKO_MODEL:-$tmodel}"
    export TAKO_JWT_SECRET="${TAKO_JWT_SECRET:-dev-only-jwt-secret-change-me-32bytes}"
    export TAKO_DATA_KEY="${TAKO_DATA_KEY:-data-key-aaaaaaaaaaaaaaaaaaaaaaaa32}"
    exec "$MSL_BIN" -engine "127.0.0.1:$port" -pg "$DSN" -redis "$MSL_REDIS_URL" \
      -workspace "$MSL_WS" -task-interval=-1s
  ) >>"$MSL_ELOG" 2>&1 &
  MSL_ENGINE_PID=$!
  for _ in $(seq 120); do
    curl -sS -m 1 -o /dev/null "http://127.0.0.1:$port/api/auth/login" 2>/dev/null && return 0
    if ! kill -0 "$MSL_ENGINE_PID" 2>/dev/null; then
      echo "缺环境，未跑：引擎启动即退（日志 $MSL_ELOG）" >&2
      tail -30 "$MSL_ELOG" >&2 2>/dev/null
      exit 2
    fi
    sleep 0.5
  done
  echo "缺环境，未跑：引擎 60s 没起来（日志 $MSL_ELOG）" >&2
  tail -30 "$MSL_ELOG" >&2 2>/dev/null
  exit 2
}

# ===== 三格 API ==============================================================

# msl_put_slot 写自己的一格。$1=token $2=slot $3=ref $4=baseUrl $5=protocol $6=apiKey
# （apiKey 空 = 字段缺席 = 保留旧密钥）。打印响应体。
msl_put_slot(){
  local tok="$1" slot="$2" ref="$3" base="$4" proto="$5" key="$6" body
  if [ -n "$key" ]; then
    body=$(jq -cn --arg r "$ref" --arg b "$base" --arg p "$proto" --arg k "$key" \
      '{ref:$r,baseUrl:$b,protocol:$p,apiKey:$k}')
  else
    body=$(jq -cn --arg r "$ref" --arg b "$base" --arg p "$proto" '{ref:$r,baseUrl:$b,protocol:$p}')
  fi
  curl -sS -X PUT "$B/api/me/model-slots/$slot" -H "Authorization: Bearer $tok" \
    -H 'Content-Type: application/json' -d "$body"
}

# msl_del_slot 删自己的一格。$1=token $2=slot。打印响应体。
msl_del_slot(){
  curl -sS -X DELETE "$B/api/me/model-slots/$2" -H "Authorization: Bearer $1"
}

# msl_slots 读自己的三格视图。$1=token。
msl_slots(){ curl -sS "$B/api/me/model-slots" -H "Authorization: Bearer $1"; }

# msl_effective 读三格此刻生效的那一份。$1=token。
msl_effective(){ curl -sS "$B/api/me/model-slots/effective" -H "Authorization: Bearer $1"; }

# msl_member_slot 读被代配那位的那一格。$1=token $2=tenant $3=user_id $4=slot。
msl_member_slot(){
  curl -sS "$B/api/tenants/$2/members/$3/model-slots/$4" -H "Authorization: Bearer $1"
}

# msl_put_member_slot 管理员代配。$1=token $2=tenant $3=user_id $4=slot $5=body(json)。
msl_put_member_slot(){
  curl -sS -X PUT "$B/api/tenants/$2/members/$3/model-slots/$4" -H "Authorization: Bearer $1" \
    -H 'Content-Type: application/json' -d "$5"
}

# msl_del_member_slot 管理员清代配。$1=token $2=tenant $3=user_id $4=slot。
msl_del_member_slot(){
  curl -sS -X DELETE "$B/api/tenants/$2/members/$3/model-slots/$4" -H "Authorization: Bearer $1"
}

# ===== 组织成员 ==============================================================

# msl_add_member 把一位已有账号加进组织。$1=owner token $2=tenant $3=email $4=role。
msl_add_member(){
  curl -sS -X POST "$B/api/tenants/$2/members" -H "Authorization: Bearer $1" \
    -H 'Content-Type: application/json' -d '{"email":"'"$3"'","role":"'"$4"'"}'
}

# msl_switch_tenant 切到另一个组织。$1=token $2=tenant $3=refreshToken → 打印新的 accessToken。
#
# Bearer 路径（带 Authorization 头）要 tenantId + refreshToken：换组织时旧 refresh 被撤销。
msl_switch_tenant(){
  curl -sS -X POST "$B/api/auth/switch-tenant" -H "Authorization: Bearer $1" \
    -H 'Content-Type: application/json' \
    -d '{"tenantId":"'"$2"'","refreshToken":"'"$3"'"}' | jq -r '.data.accessToken // empty'
}

# msl_login 登录取 token。$1=email $2=password → 打印 accessToken。
msl_login(){
  curl -sS -X POST "$B/api/auth/login" -H 'Content-Type: application/json' \
    -d '{"email":"'"$1"'","password":"'"$2"'"}' | jq -r '.data.accessToken // empty'
}

# ===== 杂项 ================================================================

# msl_wait_jobs_kind 等某一类记忆任务收口（无 pending/running）。$1=kind $2=超时秒。
msl_wait_jobs_kind(){
  local kind="$1" deadline=$((SECONDS + ${2:-180})) n
  while [ "$SECONDS" -lt "$deadline" ]; do
    n=$(ml_sql "SELECT count(*) FROM memory_jobs WHERE tenant_id='$TEN' AND kind='$kind' AND status IN ('pending','running')")
    if [ "${n:-1}" = "0" ]; then return 0; fi
    sleep 1
  done
  return 1
}

# msl_recall 打一次召回预览。$1=token $2=query → 打印响应体。
msl_recall(){
  curl -sS -G "$B/api/memory/recall" --data-urlencode "q=$2" -H "Authorization: Bearer $1"
}

# msl_answer_of 把帧里的 delta 拼成一段回答。参数是 FRAMES（ml_frames 之后）。
# 用 jq -rs：-r 是原始输出（不带引号），不然拿回来的是 "\"…\"" 这种带转义的壳。
msl_answer_of(){ printf '%s' "$FRAMES" | jq -rs '[.[].data.frames[]? | select(.kind=="delta") | .text] | join("")' 2>/dev/null; }

# msl_terminal_status 读最后一场 run 的 terminal 帧状态（complete/error）。
msl_terminal_status(){
  printf '%s' "$FRAMES" | jq -rs '[.[].data.frames[]? | select(.kind=="terminal")][-1].status // ""' 2>/dev/null
}
