-- 외부(공공데이터 API 등)가 보고한 "지금 비어 있는 병상 수"로 용량을 맞춘다.
-- 외부 가용 수에는 이미 입원한(OCCUPIED) 우리 환자가 빠져 있지만, 오는 중인 구급차(SOFT/HARD)는 아직 빠져 있지 않다.
-- capacity = avail + occupied 로 두면 가용 = capacity - (hard + occupied + soft) = avail - (soft + hard) 가 되어
-- 이중 차감이 없다. 병상이 늘면 같은 호출 안에서 대기열을 승계한다.
-- ARGV: now_ms, avail
local now, avail = tonumber(ARGV[1]), tonumber(ARGV[2])
if avail < 0 then avail = 0 end

reap(now)
local occ = tonumber(redis.call('HGET', META, 'occupied') or 0) or 0
redis.call('HSET', META, 'capacity', avail + occ)
promote(now)
return reply(1, 'AVAILABLE')
