-- field: searchPosts
SELECT coalesce(json_agg(__s_2.data), '[]'::json) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS data
  FROM "public"."search_posts"("term" => $1::"pg_catalog"."text") AS __t_1
  LIMIT 6
) AS __s_2
-- args: ["graphql"]

-- field: searchPosts
SELECT coalesce(json_agg(CASE WHEN __s_2.n > (100 + $2::bigint) THEN '{  "pdbqCut":true  }'::json ELSE __s_2.data END), '[]'::json) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS data, row_number() OVER () AS n
  FROM "public"."search_posts"("term" => $1::"pg_catalog"."text") AS __t_1
  LIMIT 101
  OFFSET $2::bigint
) AS __s_2
-- args: ["graphql",5]

-- field: moodMoods
SELECT coalesce(json_agg(to_json(CASE __v.v WHEN 'happy' THEN 'HAPPY' WHEN 'ok' THEN 'OK' WHEN 'sad' THEN 'SAD' END)), '[]'::json) AS data
FROM (
  SELECT v
  FROM "public"."mood_moods"() AS __v(v)
  LIMIT 1
  OFFSET $1::bigint
) AS __v
-- args: [1]

-- field: userById
SELECT json_build_object('tagWords', (SELECT coalesce(json_agg(__v_2.v), '[]'::json) AS data
FROM (
  SELECT v
  FROM "public"."users_tag_words"("u" => ROW(__t_1."id", __t_1."email", __t_1."full_name", __t_1."mood", __t_1."settings", __t_1."tags", __t_1."balance", __t_1."created_at", __t_1."address", __t_1."prev_addresses", __t_1."moods")::"public"."users") AS __v_2(v)
  LIMIT 2
) AS __v_2)) AS data
FROM "public"."users" AS __t_1
WHERE __t_1."id" = $1
LIMIT 1
-- args: [1]

