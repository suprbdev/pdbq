-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."users" AS __t_1
  WHERE __t_1."settings"::jsonb @> $1::jsonb AND __t_1."settings"::jsonb ? $2 AND __t_1."settings" IS NOT NULL
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: ["{\"a\":1}","a"]

-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."users" AS __t_1
  WHERE __t_1."settings"::jsonb = $1
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: ["{\"a\":1}"]

-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."settings"::jsonb DESC NULLS LAST, __t_1."id" ASC) AS __rn
  FROM "public"."users" AS __t_1
  WHERE ((__t_1."settings"::jsonb < (SELECT __a."settings"::jsonb FROM "public"."users" AS __a WHERE __a."id" = $1) OR (__t_1."settings"::jsonb IS NULL AND (SELECT __a."settings"::jsonb FROM "public"."users" AS __a WHERE __a."id" = $1) IS NOT NULL)) OR (__t_1."settings"::jsonb IS NOT DISTINCT FROM (SELECT __a."settings"::jsonb FROM "public"."users" AS __a WHERE __a."id" = $1) AND __t_1."id" > $2))
  ORDER BY __t_1."settings"::jsonb DESC NULLS LAST, __t_1."id" ASC
  LIMIT 2
) AS __s_2
GROUP BY ()
-- args: ["1","1"]

-- field: allUsers
SELECT json_build_object('totalCount', (SELECT count(*) FROM (SELECT DISTINCT __c_4."settings"::jsonb FROM "public"."users" AS __c_4) AS __c_5)::int, 'nodes', coalesce(json_agg(__s_3.ndata ORDER BY __s_3.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, __t_1.__rn
  FROM (
    SELECT __d_2.*, row_number() OVER (ORDER BY __d_2.__rn0) AS __rn
    FROM (
      SELECT DISTINCT ON (__t_1."settings"::jsonb) __t_1."id", row_number() OVER (ORDER BY __t_1."settings"::jsonb ASC, __t_1."id" ASC) AS __rn0
      FROM "public"."users" AS __t_1
      ORDER BY __t_1."settings"::jsonb ASC, __t_1."id" ASC
      LIMIT 100
    ) AS __d_2
  ) AS __t_1
) AS __s_3
GROUP BY ()
-- args: null

