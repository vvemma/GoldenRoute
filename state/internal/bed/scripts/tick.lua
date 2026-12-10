-- 주기 점검: 만료 회수 + 대기열 승계, 가용 병상 수 반환
-- ARGV: now_ms
local now = tonumber(ARGV[1])
reap(now)
promote(now)
return reply(capacity() - used(), 'TICK')
