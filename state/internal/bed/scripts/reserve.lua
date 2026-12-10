-- 임시 선점: AVAILABLE → SOFT_LOCKED (자리가 없으면 QUEUED 또는 FULL)
-- ARGV: id, now_ms, ttl_ms, ambulanceId, ktas, queueScore(빈 문자열이면 대기열에 넣지 않음)
local id, now, ttl = ARGV[1], tonumber(ARGV[2]), tonumber(ARGV[3])
local amb, ktas, qscore = ARGV[4], ARGV[5], ARGV[6]

reap(now)
promote(now)

local cur = redis.call('HGET', rkey(id), 'state')
if cur == 'SOFT_LOCKED' or cur == 'HARD_LOCKED' or cur == 'OCCUPIED' or cur == 'QUEUED' then
  return reply(1, cur) -- 같은 예약 ID 재요청은 멱등
end

redis.call('HSET', rkey(id), 'ambulance', amb, 'ktas', ktas, 'ttl_ms', ttl, 'created_at', now)
redis.call('PERSIST', rkey(id))

if capacity() - used() > 0 then
  redis.call('ZADD', SOFT, now + ttl, id)
  redis.call('HSET', rkey(id), 'expires_at', now + ttl)
  set_state(id, 'SOFT_LOCKED', 'reserved', now)
  return reply(1, 'SOFT_LOCKED')
end

if qscore ~= '' then
  redis.call('ZADD', QUEUE, qscore, id)
  set_state(id, 'QUEUED', 'full', now)
  return reply(0, 'QUEUED')
end

redis.call('DEL', rkey(id))
return reply(0, 'FULL')
