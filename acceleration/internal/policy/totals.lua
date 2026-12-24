-- This file keeps one total per router under a shared key, in a hash beside the hash of its
-- holds, so a check can read one field per router instead of one per hold. A field is the
-- router's id, and its value is "<micros>:<expires unix ms>:<version>", the expiry by Redis's
-- own clock.
--
-- writeTotal puts the router's total, given as "<micros>:<ttl ms>:<version>", into the hash at key.
-- A version lower than the stored one changes nothing, since that write is a late reply and the
-- stored total is newer. A total of 0 removes the field. It drops the expired fields of every
-- router and keeps the hash until its last field expires.
--
-- It refuses a total before it reads or writes anything. The micros and the version have at most
-- 15 digits, which a Lua number holds exactly, and are stored as sent, since Lua prints a longer
-- number in exponent form that no later call can read. The ttl is at most a day, well above the
-- longest a hold is shared (80 minutes at the defaults, for a granted hold), so the expiry stays
-- an exact integer.
--
-- A caller that writes a hold in the same call passes its micros and expiry as holdMicros and
-- holdExpires. The total is then at least that hold: it is never smaller, and never ends sooner.
local maxTotalDigits, maxTotalTTL = 15, 86400000
local function writeTotal(key, me, value, now, holdMicros, holdExpires)
	local micros, ttl, sent = string.match(value or '', '^(%d+):(%d+):(%d+)$')
	assert(sent, 'the total must be "<micros>:<ttl ms>:<version>"')
	assert(#micros <= maxTotalDigits, 'the total must have at most ' .. maxTotalDigits .. ' digits of micros')
	assert(#sent <= maxTotalDigits, 'the total must have a version of at most ' .. maxTotalDigits .. ' digits')
	assert(tonumber(ttl) >= 1 and tonumber(ttl) <= maxTotalTTL, 'the total must have a ttl of 1 to ' .. maxTotalTTL .. ' ms')
	local version = tonumber(sent)
	if holdMicros and tonumber(holdMicros) > tonumber(micros) then
		micros = holdMicros
	end
	local all = redis.call('HGETALL', key)
	local latest, write = 0, true
	for i = 1, #all, 2 do
		local _, expires, stored = string.match(all[i + 1], '^(%d+):(%d+):(%d+)$')
		expires = tonumber(expires)
		if not expires or expires <= now then
			redis.call('HDEL', key, all[i])
		elseif all[i] ~= me then
			latest = math.max(latest, expires)
		elseif tonumber(stored) > version then
			write = false
			latest = math.max(latest, expires)
		end
	end
	if write and tonumber(micros) == 0 then
		redis.call('HDEL', key, me)
	elseif write then
		local expires = math.max(now + tonumber(ttl), holdExpires or 0)
		redis.call('HSET', key, me, micros .. ':' .. string.format('%d', expires) .. ':' .. sent)
		latest = math.max(latest, expires)
	end
	if latest > 0 then
		redis.call('PEXPIREAT', key, latest)
	end
end
