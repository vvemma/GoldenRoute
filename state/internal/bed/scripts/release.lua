-- 롤백(노쇼 해제): SOFT_LOCKED / QUEUED / HARD_LOCKED → RELEASED, 곧바로 대기열 승계
-- ARGV: id, now_ms, reason (cancel | reroute | route_deviation | eta_delay ...)
local id, now, reason = ARGV[1], tonumber(ARGV[2]), ARGV[3]

reap(now)

local cur = redis.call('HGET', rkey(id), 'state') or ''
if cur == false then cur = '' end

if cur == 'SOFT_LOCKED' then
  redis.call('ZREM', SOFT, id)
elseif cur == 'QUEUED' then
  redis.call('ZREM', QUEUE, id)
elseif cur == 'HARD_LOCKED' then
  redis.call('HINCRBY', META, 'hard', -1)
else
  promote(now)
  return reply(0, cur)
end

set_state(id, 'RELEASED', reason, now)
finish(id)
promote(now)
return reply(1, 'RELEASED')
