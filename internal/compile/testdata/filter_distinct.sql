-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."users" AS __t_1
  WHERE (__t_1."email" <> $1) IS NOT FALSE AND (__t_1."mood" <> $2) IS NOT FALSE
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: ["a@example.com","happy"]

-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."users" AS __t_1
  WHERE (__t_1."email" = $1 AND __t_1."email" IS NOT NULL) AND (__t_1."tags" = $2 AND __t_1."tags" IS NOT NULL)
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: ["a@example.com",["admin"]]

-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."users" AS __t_1
  WHERE NOT ((__t_1."mood" = $1 AND __t_1."mood" IS NOT NULL))
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: ["happy"]

-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."users" AS __t_1
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: null

