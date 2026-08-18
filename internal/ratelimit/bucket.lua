-- ADR-002: atomic refill-and-take on two token buckets (requests, tokens).
-- Either both buckets are charged or neither is.
--
-- KEYS[1] requests bucket   KEYS[2] tokens bucket
-- ARGV[1] req rate (per ms) ARGV[2] req burst  ARGV[3] req cost
-- ARGV[4] tok rate (per ms) ARGV[5] tok burst  ARGV[6] tok cost
-- ARGV[7] now (ms)          ARGV[8] ttl (ms)
--
-- Returns {allowed(0|1), retry_after_ms, which("requests"|"tokens"|"")}.
-- The maths mirror take() in bucket.go, which is what the unit tests cover.

local now = tonumber(ARGV[7])
local ttl = tonumber(ARGV[8])

local function refill(key, rate, burst)
  local tokens = tonumber(redis.call('HGET', key, 'tokens'))
  local last = tonumber(redis.call('HGET', key, 'last'))
  if tokens == nil or last == nil then
    return burst
  end
  local elapsed = now - last
  if elapsed < 0 then elapsed = 0 end
  return math.min(burst, tokens + elapsed * rate)
end

local function retry_after(tokens, cost, rate)
  if rate <= 0 then return ttl end
  return math.ceil((cost - tokens) / rate)
end

local r_rate, r_burst, r_cost = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local t_rate, t_burst, t_cost = tonumber(ARGV[4]), tonumber(ARGV[5]), tonumber(ARGV[6])

local r_tokens = refill(KEYS[1], r_rate, r_burst)
local t_tokens = refill(KEYS[2], t_rate, t_burst)

local allowed, retry, which = 1, 0, ''
if r_tokens < r_cost then
  allowed, retry, which = 0, retry_after(r_tokens, r_cost, r_rate), 'requests'
elseif t_tokens < t_cost then
  allowed, retry, which = 0, retry_after(t_tokens, t_cost, t_rate), 'tokens'
else
  r_tokens = r_tokens - r_cost
  t_tokens = t_tokens - t_cost
end

redis.call('HSET', KEYS[1], 'tokens', r_tokens, 'last', now)
redis.call('PEXPIRE', KEYS[1], ttl)
redis.call('HSET', KEYS[2], 'tokens', t_tokens, 'last', now)
redis.call('PEXPIRE', KEYS[2], ttl)

return {allowed, retry, which}
