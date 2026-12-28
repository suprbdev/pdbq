-- field: allVisits
SELECT json_build_object('byWeek', (SELECT coalesce(json_agg(__g_4.data ORDER BY __g_4.__k1), '[]'::json) FROM (
  SELECT json_build_object('keys', json_build_array(to_jsonb(date_trunc('week', __a_3."visited_on"::timestamp)::date) #>> '{}'), 'count', (count(*))::text) AS data, date_trunc('week', __a_3."visited_on"::timestamp)::date AS __k1
  FROM "public"."visits" AS __a_3
  WHERE __a_3."id" > $2
  GROUP BY date_trunc('week', __a_3."visited_on"::timestamp)::date
  ORDER BY __k1
  LIMIT 100
) AS __g_4), 'byMonth', (SELECT coalesce(json_agg(__g_6.data ORDER BY __g_6.__k1, __g_6.__k2), '[]'::json) FROM (
  SELECT json_build_object('keys', json_build_array(to_jsonb(date_trunc('month', __a_5."local_at")) #>> '{}', to_jsonb(__a_5."visited_on") #>> '{}')) AS data, date_trunc('month', __a_5."local_at") AS __k1, __a_5."visited_on" AS __k2
  FROM "public"."visits" AS __a_5
  WHERE __a_5."id" > $3
  GROUP BY date_trunc('month', __a_5."local_at"), __a_5."visited_on"
  ORDER BY __k1, __k2
  LIMIT 100
) AS __g_6), 'byQuarter', (SELECT coalesce(json_agg(__g_8.data ORDER BY __g_8.__k1, __g_8.__k2), '[]'::json) FROM (
  SELECT json_build_object('keys', json_build_array(to_jsonb(date_trunc('quarter', __a_7."seen_at")) #>> '{}', to_jsonb(date_trunc('year', __a_7."seen_at")) #>> '{}')) AS data, date_trunc('quarter', __a_7."seen_at") AS __k1, date_trunc('year', __a_7."seen_at") AS __k2
  FROM "public"."visits" AS __a_7
  WHERE __a_7."id" > $4
  GROUP BY date_trunc('quarter', __a_7."seen_at"), date_trunc('year', __a_7."seen_at")
  HAVING max(__a_7."seen_at") > $5
  ORDER BY __k1, __k2
  LIMIT 100
) AS __g_8), 'byWeekday', (SELECT coalesce(json_agg(__g_10.data ORDER BY __g_10.__k1, __g_10.__k2), '[]'::json) FROM (
  SELECT json_build_object('keys', json_build_array(to_jsonb(extract(isodow FROM __a_9."visited_on")::int) #>> '{}', to_jsonb(extract(isodow FROM __a_9."seen_at")::int) #>> '{}'), 'count', (count(*))::text) AS data, extract(isodow FROM __a_9."visited_on")::int AS __k1, extract(isodow FROM __a_9."seen_at")::int AS __k2
  FROM "public"."visits" AS __a_9
  WHERE __a_9."id" > $6
  GROUP BY extract(isodow FROM __a_9."visited_on")::int, extract(isodow FROM __a_9."seen_at")::int
  ORDER BY __k1, __k2
  LIMIT 100
) AS __g_10), 'byHour', (SELECT coalesce(json_agg(__g_12.data ORDER BY __g_12.__k1, __g_12.__k2), '[]'::json) FROM (
  SELECT json_build_object('keys', json_build_array(to_jsonb(extract(hour FROM __a_11."local_at")::int) #>> '{}', to_jsonb(extract(hour FROM __a_11."seen_at")::int) #>> '{}'), 'count', (count(*))::text) AS data, extract(hour FROM __a_11."local_at")::int AS __k1, extract(hour FROM __a_11."seen_at")::int AS __k2
  FROM "public"."visits" AS __a_11
  WHERE __a_11."id" > $7
  GROUP BY extract(hour FROM __a_11."local_at")::int, extract(hour FROM __a_11."seen_at")::int
  ORDER BY __k1, __k2
  LIMIT 100
) AS __g_12)) AS data
FROM (
  SELECT row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."visits" AS __t_1
  WHERE __t_1."id" > $1
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: [1,1,1,1,"2026-01-01",1,1]

