-- field: userById
SELECT json_build_object('tagWords', (SELECT coalesce(json_agg(__v_2.v), '[]'::json) AS data
FROM (
  SELECT v
  FROM "public"."users_tag_words"("u" => ROW(__t_1."id", __t_1."email", __t_1."full_name", __t_1."mood", __t_1."settings", __t_1."tags", __t_1."balance", __t_1."created_at", __t_1."address", __t_1."prev_addresses", __t_1."moods")::"public"."users") AS __v_2(v)
  LIMIT 2
) AS __v_2), 'recentPosts', (
  WITH __f_3 AS MATERIALIZED (
    SELECT * FROM "public"."users_recent_posts"("u" => ROW(__t_1."id", __t_1."email", __t_1."full_name", __t_1."mood", __t_1."settings", __t_1."tags", __t_1."balance", __t_1."created_at", __t_1."address", __t_1."prev_addresses", __t_1."moods")::"public"."users", "n" => $1::"pg_catalog"."int4")
  )
  SELECT json_build_object('totalCount', (SELECT count(*) FROM __f_3 AS __c_6)::int, 'nodes', coalesce(json_agg(__s_5.ndata ORDER BY __s_5.__rn ASC) FILTER (WHERE __s_5.__rn <= $2), '[]'::json), 'pageInfo', json_build_object('hasNextPage', (count(*) > $2))) AS data
  FROM (
    SELECT json_build_object('title', __t_4."title") AS ndata, row_number() OVER () AS __rn
    FROM __f_3 AS __t_4
    LIMIT 3
  ) AS __s_5
  GROUP BY ()
)) AS data
FROM "public"."users" AS __t_1
WHERE __t_1."id" = $3
LIMIT 1
-- args: [3,2,1]

