-- One reservation of an organization with no paid credit, checked against the holds of every
-- router and written in the same step, so two routers can never both spend the same balance.
-- The hash is the organization's from holds.lua, with the same fields and values.
--
-- KEYS[1] is the hash. ARGV[1] is the calling router's id, ARGV[2] the usage id, ARGV[3] the
-- hold as "<micros>:<ttl ms>", and ARGV[4] the room: the balance less this router's other holds.
-- Another router's field with the same usage id does not count, since it is the same work.
-- KEYS[2], when given, is the hash of the routers' totals (totals.lua, which runs before this
-- file), and ARGV[5] is this router's total including the hold. The total is written only when
-- the hold is. It holds at least the micros of the hold and lives at least as long, since a
-- renewal keeps more, or longer, than this call asked for. The call is refused before it writes
-- anything when only one of KEYS[2] and ARGV[5] is given.
--
-- It skips the expired fields, which the flush (holds.lua) drops. It writes this router's field
-- only when the room less what the other routers hold covers the hold. It returns 1 when it wrote
-- the field, else 0, and what the other routers hold. It never lowers this router's field for the id, since a reply that comes
-- back late must not leave Redis holding less than this router does: only the flush lowers it.
assert((KEYS[2] ~= nil) == (ARGV[5] ~= nil), 'the totals key and the total must be given together')
local time = redis.call('TIME')
local now = tonumber(time[1]) * 1000 + math.floor(tonumber(time[2]) / 1000)
local me, id = ARGV[1], ARGV[2]
local micros, ttl = string.match(ARGV[3], '^(%d+):(%d+)$')
local room = tonumber(ARGV[4])
local field = id .. ':' .. me
local all = redis.call('HGETALL', KEYS[1])
local others, latest, mine, mineExpires = 0, 0, nil, 0
for i = 1, #all, 2 do
	local owner = string.match(all[i], ':([^:]*)$')
	local held, expires = string.match(all[i + 1], '^(-?%d+):(%d+)$')
	expires = tonumber(expires)
	if expires and expires > now then
		if expires > latest then
			latest = expires
		end
		if all[i] == field then
			mine, mineExpires = held, expires
		elseif owner ~= me and string.sub(all[i], 1, #id + 1) ~= id .. ':' then
			others = others + tonumber(held)
		end
	end
end
local written = 0
if room - others >= tonumber(micros) then
	local expires = math.max(now + tonumber(ttl), mineExpires)
	if mine and tonumber(mine) > tonumber(micros) then
		micros = mine
	end
	if KEYS[2] then
		writeTotal(KEYS[2], me, ARGV[5], now, micros, expires)
	end
	redis.call('HSET', KEYS[1], field, micros .. ':' .. expires)
	written = 1
	if expires > latest then
		latest = expires
	end
end
if latest > 0 then
	redis.call('PEXPIREAT', KEYS[1], latest)
end
return { written, others }
