-- ETA 갱신: SOFT_LOCKED 의 만료 시각을 새 ETA + 버퍼로 옮긴다.
-- (지연 허용치 판단은 호출 측 정책이 하고, 넘으면 release 를 부른다.)
-- ARGV: id, now_ms, newExpiresAt_ms
local id, now, exp = ARGV[1], tonumber(ARGV[2]), tonumber(ARGV[3])

reap(now)
promote(now)

local cur = redis.call('HGET', rkey(id), 'state')
if cur ~= 'SOFT_LOCKED' then
  return reply(0, cur or '')
end
redis.call('ZADD', SOFT, 'XX', exp, id)
redis.call('HSET', rkey(id), 'expires_at', exp)
return reply(1, 'SOFT_LOCKED')
