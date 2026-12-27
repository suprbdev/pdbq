-- field: allPosts
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."posts" AS __t_1
  ORDER BY __t_1."id" ASC
  LIMIT 2
) AS __s_2
GROUP BY ()
-- args: null

-- field: allPosts
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."posts" AS __t_1
  ORDER BY __t_1."id" ASC
  LIMIT 2
) AS __s_2
GROUP BY ()
-- args: null

-- field: allPosts
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" DESC) AS __rn
  FROM "public"."posts" AS __t_1
  WHERE __t_1."id" < $1
  ORDER BY __t_1."id" DESC
  LIMIT 2
) AS __s_2
GROUP BY ()
-- args: ["3"]

-- field: allPosts
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."title" DESC, __t_1."id" DESC) AS __rn
  FROM "public"."posts" AS __t_1
  ORDER BY __t_1."title" DESC, __t_1."id" DESC
  LIMIT 2
) AS __s_2
GROUP BY ()
-- args: null

