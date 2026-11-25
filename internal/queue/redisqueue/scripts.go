package redisqueue

import "github.com/redis/go-redis/v9"

// Every state change that must be atomic is one Lua script. Times come from Redis TIME
// so delays and deadlines do not depend on any client's clock. Job hashes are addressed
// by prefix + id inside scripts; they share the queue's {q} hash tag, so they always sit
// on the same Redis Cluster slot as the declared keys.

// enqueueScript
// KEYS: 1 job hash, 2 unique key (job hash when none), 3 delayed zset, 4 lane stream
// ARGV: 1 has_unique, 2 id, 3 kind, 4 lane, 5 payload, 6 delay_ms, 7 unique_ttl_ms, 8 unique key
// Returns 1, or 0 when the unique key is already held.
var enqueueScript = redis.NewScript(`
if ARGV[1] == '1' then
  if not redis.call('SET', KEYS[2], ARGV[2], 'NX', 'PX', ARGV[7]) then return 0 end
end
redis.call('HSET', KEYS[1], 'kind', ARGV[3], 'lane', ARGV[4], 'payload', ARGV[5], 'attempt', 0, 'unique', ARGV[8])
local delay = tonumber(ARGV[6])
if delay > 0 then
  local t = redis.call('TIME')
  local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
  redis.call('ZADD', KEYS[3], now + delay, ARGV[4] .. '|' .. ARGV[2])
else
  redis.call('XADD', KEYS[4], '*', 'id', ARGV[2])
end
return 1
`)

// fetchScript starts up to n deliveries in one atomic step, so no job can be read but
// left without a deadline if a worker dies between two calls. In order it:
//  1. moves due delayed jobs onto their lane stream;
//  2. reclaims deliveries whose own deadline passed (the deadline is set by the worker
//     that took the job, so a worker with a shorter timeout cannot steal a running job);
//  3. reads new transactional entries, then new bulk entries.
//
// A reclaimed job that already used its attempts is returned with verdict "bury" and kept
// in the inflight set for 60s, so it is retried if the burying worker dies.
//
// KEYS: 1 delayed zset, 2 transactional stream, 3 bulk stream, 4 inflight zset
// ARGV: 1 group, 2 consumer, 3 n, 4 visibility_ms, 5 max_attempts, 6 job key prefix
// Returns a flat list of 8-tuples: verdict, lane, entry id, job id, attempt, kind, payload, unique.
var fetchScript = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local n = tonumber(ARGV[3])
local vis = tonumber(ARGV[4])
local maxa = tonumber(ARGV[5])
local out = {}
local count = 0

local function stream_of(lane)
  if lane == 'transactional' then return KEYS[2] end
  return KEYS[3]
end

local due = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', now, 'LIMIT', 0, 200)
for _, m in ipairs(due) do
  redis.call('ZREM', KEYS[1], m)
  local sep = string.find(m, '|', 1, true)
  redis.call('XADD', stream_of(string.sub(m, 1, sep - 1)), '*', 'id', string.sub(m, sep + 1))
end

local function start(lane, eid, id, reclaimed)
  local job = ARGV[6] .. id
  local member = lane .. '|' .. eid .. '|' .. id
  if redis.call('EXISTS', job) == 0 then
    redis.call('XACK', stream_of(lane), ARGV[1], eid)
    redis.call('XDEL', stream_of(lane), eid)
    redis.call('ZREM', KEYS[4], member)
    return
  end
  local attempt = tonumber(redis.call('HGET', job, 'attempt'))
  local verdict = 'run'
  if reclaimed and attempt >= maxa then
    verdict = 'bury'
    redis.call('ZADD', KEYS[4], now + 60000, member)
  else
    attempt = redis.call('HINCRBY', job, 'attempt', 1)
    redis.call('ZADD', KEYS[4], now + vis, member)
  end
  local f = redis.call('HMGET', job, 'kind', 'payload', 'unique')
  out[#out + 1] = verdict
  out[#out + 1] = lane
  out[#out + 1] = eid
  out[#out + 1] = id
  out[#out + 1] = attempt
  out[#out + 1] = f[1] or ''
  out[#out + 1] = f[2] or ''
  out[#out + 1] = f[3] or ''
  count = count + 1
end

local expired = redis.call('ZRANGEBYSCORE', KEYS[4], '-inf', now, 'LIMIT', 0, n)
for _, m in ipairs(expired) do
  if count >= n then break end
  local a = string.find(m, '|', 1, true)
  local b = string.find(m, '|', a + 1, true)
  local lane = string.sub(m, 1, a - 1)
  local eid = string.sub(m, a + 1, b - 1)
  local claimed = redis.call('XCLAIM', stream_of(lane), ARGV[1], ARGV[2], 0, eid)
  if #claimed == 0 then
    redis.call('ZREM', KEYS[4], m)
  else
    start(lane, eid, string.sub(m, b + 1), true)
  end
end

for _, s in ipairs({{KEYS[2], 'transactional'}, {KEYS[3], 'bulk'}}) do
  if count >= n then break end
  local res = redis.call('XREADGROUP', 'GROUP', ARGV[1], ARGV[2], 'COUNT', n - count, 'STREAMS', s[1], '>')
  if res then
    for _, e in ipairs(res[1][2]) do
      local id = nil
      local fields = e[2]
      for i = 1, #fields, 2 do
        if fields[i] == 'id' then id = fields[i + 1] end
      end
      if id then
        start(s[2], e[1], id, false)
      else
        redis.call('XACK', s[1], ARGV[1], e[1])
        redis.call('XDEL', s[1], e[1])
      end
    end
  end
end
return out
`)

// The settle scripts first check that the job's attempt is still the one that was
// delivered. If not, the job was redelivered and this result is stale: it is ignored.

// ackScript
// KEYS: 1 job hash, 2 stream, 3 unique key (job hash when none), 4 inflight zset
// ARGV: 1 attempt, 2 entry id, 3 group, 4 job id, 5 has_unique, 6 inflight member
var ackScript = redis.NewScript(`
if redis.call('HGET', KEYS[1], 'attempt') ~= ARGV[1] then return 0 end
redis.call('XACK', KEYS[2], ARGV[3], ARGV[2])
redis.call('XDEL', KEYS[2], ARGV[2])
redis.call('ZREM', KEYS[4], ARGV[6])
redis.call('DEL', KEYS[1])
if ARGV[5] == '1' and redis.call('GET', KEYS[3]) == ARGV[4] then redis.call('DEL', KEYS[3]) end
return 1
`)

// retryScript
// KEYS: 1 job hash, 2 stream, 3 delayed zset, 4 inflight zset
// ARGV: 1 attempt, 2 entry id, 3 group, 4 job id, 5 delay_ms, 6 lane, 7 inflight member
var retryScript = redis.NewScript(`
if redis.call('HGET', KEYS[1], 'attempt') ~= ARGV[1] then return 0 end
redis.call('XACK', KEYS[2], ARGV[3], ARGV[2])
redis.call('XDEL', KEYS[2], ARGV[2])
redis.call('ZREM', KEYS[4], ARGV[7])
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
redis.call('ZADD', KEYS[3], now + tonumber(ARGV[5]), ARGV[6] .. '|' .. ARGV[4])
return 1
`)

// buryScript
// KEYS: 1 job hash, 2 stream, 3 dead list, 4 unique key (job hash when none), 5 inflight zset
// ARGV: 1 attempt, 2 entry id, 3 group, 4 job id, 5 has_unique, 6 max dead, 7 dead job JSON, 8 inflight member
var buryScript = redis.NewScript(`
if redis.call('HGET', KEYS[1], 'attempt') ~= ARGV[1] then return 0 end
redis.call('XACK', KEYS[2], ARGV[3], ARGV[2])
redis.call('XDEL', KEYS[2], ARGV[2])
redis.call('ZREM', KEYS[5], ARGV[8])
redis.call('RPUSH', KEYS[3], ARGV[7])
redis.call('LTRIM', KEYS[3], -tonumber(ARGV[6]), -1)
redis.call('DEL', KEYS[1])
if ARGV[5] == '1' and redis.call('GET', KEYS[4]) == ARGV[4] then redis.call('DEL', KEYS[4]) end
return 1
`)
