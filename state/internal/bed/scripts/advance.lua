-- 정방향 전이
--   confirm  : SOFT_LOCKED → HARD_LOCKED  (지오펜스 1km 진입)
--   handover : HARD_LOCKED → OCCUPIED     (환자 인계)
--   discharge: OCCUPIED    → COMPLETED    (병상 반납, 대기열 승계)
-- ARGV: id, now_ms, action
local id, now, action = ARGV[1], tonumber(ARGV[2]), ARGV[3]

reap(now)
promote(now)

local cur = redis.call('HGET', rkey(id), 'state') or ''
if cur == false then cur = '' end

if action == 'confirm' and cur == 'SOFT_LOCKED' then
  redis.call('ZREM', SOFT, id)
  redis.call('HINCRBY', META, 'hard', 1)
  set_state(id, 'HARD_LOCKED', 'geofence', now)
  return reply(1, 'HARD_LOCKED')
elseif action == 'handover' and cur == 'HARD_LOCKED' then
  redis.call('HINCRBY', META, 'hard', -1)
  redis.call('HINCRBY', META, 'occupied', 1)
  set_state(id, 'OCCUPIED', 'handover', now)
  return reply(1, 'OCCUPIED')
elseif action == 'discharge' and cur == 'OCCUPIED' then
  redis.call('HINCRBY', META, 'occupied', -1)
  set_state(id, 'COMPLETED', 'discharge', now)
  finish(id)
  promote(now)
  return reply(1, 'COMPLETED')
end

return reply(0, cur)
