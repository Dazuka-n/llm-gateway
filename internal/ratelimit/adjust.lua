-- ADR-002: reconcile the token bucket after the real usage is known.
-- KEYS[1] bucket   ARGV[1] delta (positive refunds, negative charges)   ARGV[2] burst
-- The bucket may go negative (debt) so a request that overshot its estimate
-- is paid back by later refills; the ADR accepts briefly exceeding the budget.
local tokens = tonumber(redis.call('HGET', KEYS[1], 'tokens'))
if tokens == nil then
  return 0
end
tokens = math.min(tonumber(ARGV[2]), tokens + tonumber(ARGV[1]))
redis.call('HSET', KEYS[1], 'tokens', tokens)
return 1
