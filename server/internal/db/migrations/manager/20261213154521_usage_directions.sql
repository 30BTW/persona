-- Keep the existing key, counters and retention. The optional breakdown
-- travels with its row through replacement, full scans, rollups and pruning.
-- NULL means no session evidence. The unrepresented balance is not split.
ALTER TABLE machine_usage ADD COLUMN IF NOT EXISTS directions jsonb;

-- Addition of runtime deltas and rollups both reduce to one entry per
-- registered direction and role, independent of the number of sessions.
CREATE FUNCTION usage_direction_sum(parts jsonb[]) RETURNS jsonb
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT jsonb_agg(to_jsonb(part) ORDER BY direction_id, role)
    FROM (
        SELECT direction_id, role, sum("in") AS "in", sum(cache_write) AS cache_write,
               sum(cache_read) AS cache_read, sum("out") AS "out", sum(req) AS req
        FROM unnest(parts) AS bucket(data)
        CROSS JOIN LATERAL jsonb_to_recordset(bucket.data)
            AS d(direction_id text, role text, "in" bigint, cache_write bigint,
                 cache_read bigint, "out" bigint, req bigint)
        GROUP BY direction_id, role
    ) AS part
$$;
