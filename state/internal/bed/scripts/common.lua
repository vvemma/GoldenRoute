-- 모든 병상 스크립트 앞에 붙는 공통부.
--
-- KEYS[1] = 병원 키 접두사 "gr:{<hospitalId>}"
--   해시 태그 {..} 덕분에 한 병원의 키는 Redis Cluster 에서 같은 슬롯에 놓인다.
--   (스크립트가 접두사로 키를 조합하므로 단일 슬롯 전제가 필요하다.)
--
-- 파생 키
--   <P>:meta        HASH  capacity, hard, occupied
--   <P>:soft        ZSET  reservationId -> 만료 시각(ms)   (SOFT_LOCKED)
--   <P>:queue       ZSET  reservationId -> 우선순위 점수    (QUEUED)
--   <P>:resv:<id>   HASH  state, ambulance, ktas, ttl_ms, expires_at, reason ...
--   <P>:outbox      STREAM 전이 이벤트 아웃박스(r, f, t, why, at). 상태 변경과 같은 원자적 호출 안에서
--                          쌓이고, 릴레이가 bed.events 로 내보낸 뒤 XDEL 한다(stream/outbox.go).
--
-- 병상 하나는 AVAILABLE → SOFT_LOCKED → HARD_LOCKED → OCCUPIED 를 거친다.
-- 가용 병상 = capacity - (hard + occupied + |soft|).
-- TTL 은 Redis 키 만료가 아니라 ZSET 점수로 관리한다. 키 만료 콜백에서는
-- 대기열 승계를 원자적으로 할 수 없기 때문이다. 만료분 회수(reap)는
-- 모든 스크립트의 첫머리와 주기적 tick 에서 일어난다.

local P = KEYS[1]
local META, SOFT, QUEUE, OUTBOX = P .. ':meta', P .. ':soft', P .. ':queue', P .. ':outbox'
local OUTBOX_MAX = 100000 -- 릴레이가 멈췄을 때 메모리 상한(근사 트리밍)
local RETAIN_MS = 3600000 -- 끝난 예약 해시를 감사용으로 남겨 두는 시간

local function rkey(id) return P .. ':resv:' .. id end

local events = {}

local function set_state(id, to, reason, now)
  local from = redis.call('HGET', rkey(id), 'state') or ''
  if from == false then from = '' end
  redis.call('HSET', rkey(id), 'state', to, 'reason', reason, 'updated_at', now)
  table.insert(events, { id, from, to, reason })
  redis.call('XADD', OUTBOX, 'MAXLEN', '~', OUTBOX_MAX, '*', 'r', id, 'f', from, 't', to, 'why', reason, 'at', now)
end

local function finish(id)
  redis.call('PEXPIRE', rkey(id), RETAIN_MS)
end

local function capacity()
  return tonumber(redis.call('HGET', META, 'capacity') or 0) or 0
end

local function used()
  local m = redis.call('HMGET', META, 'hard', 'occupied')
  return (tonumber(m[1]) or 0) + (tonumber(m[2]) or 0) + redis.call('ZCARD', SOFT)
end

-- TTL 이 지난 임시 선점을 풀어 병상을 AVAILABLE 로 돌린다.
local function reap(now)
  local expired = redis.call('ZRANGEBYSCORE', SOFT, '-inf', now)
  for _, id in ipairs(expired) do
    redis.call('ZREM', SOFT, id)
    set_state(id, 'RELEASED', 'ttl_expired', now)
    finish(id)
  end
end

-- 빈 병상이 있는 동안 대기열의 최우선 구급차에 병상을 승계한다.
local function promote(now)
  while capacity() - used() > 0 do
    local top = redis.call('ZPOPMIN', QUEUE)
    if #top == 0 then break end
    local id = top[1]
    local ttl = tonumber(redis.call('HGET', rkey(id), 'ttl_ms') or 0) or 0
    local exp = now + ttl
    redis.call('ZADD', SOFT, exp, id)
    redis.call('HSET', rkey(id), 'expires_at', exp)
    set_state(id, 'SOFT_LOCKED', 'promoted', now)
  end
end

-- 응답: { ok(0|1), state, [id, from, to, reason]* }
local function reply(ok, state)
  local out = { ok, state or '' }
  for _, e in ipairs(events) do
    for i = 1, 4 do table.insert(out, e[i]) end
  end
  return out
end
