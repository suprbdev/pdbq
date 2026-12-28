-- field: allLocations
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."here"::text ASC, __t_1."id" ASC) AS __rn
  FROM "public"."locations" AS __t_1
  WHERE ((__t_1."here") OPERATOR("ext".<@>) point($2::float8, $1::float8)) < $3::float8 AND __t_1."here"::text = $4::text::"pg_catalog"."point"::text AND __t_1."here"::text = ANY($5::text[]::"pg_catalog"."point"[]::text[]) AND __t_1."here" IS NOT NULL AND __t_1."here"::text = $6::text::"pg_catalog"."point"::text
  ORDER BY __t_1."here"::text ASC, __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: [1,2,5,"(1, 2)",["(1, 2)"],"(1, 2)"]

