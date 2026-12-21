-- field: matchPosts
SELECT coalesce(json_agg(CASE WHEN (__v.v)::text IS NULL THEN NULL ELSE json_build_object('score', (__v.v)."score", 'post', (
  SELECT json_build_object('id', __t_1."id", 'title', __t_1."title", 'userByAuthorId', __l_3.data) AS data
  FROM "public"."posts" AS __t_1
  LEFT JOIN LATERAL (
    SELECT json_build_object('email', __t_2."email") AS data
    FROM "public"."users" AS __t_2
    WHERE __t_2."id" = __t_1."author_id"
    LIMIT 1
  ) AS __l_3 ON true
  WHERE __t_1."id" = (__v.v)."post_id"
  LIMIT 1
)) END), '[]'::json) AS data
FROM (
  SELECT v
  FROM (SELECT "public"."match_posts"() AS v) AS __v
  LIMIT 5
) AS __v
-- args: null

-- field: bestMatch
SELECT CASE WHEN (__fn.v)::text IS NULL THEN NULL ELSE json_build_object('post', (
  SELECT json_build_object('title', __t_1."title") AS data
  FROM "public"."posts" AS __t_1
  WHERE __t_1."id" = (__fn.v)."post_id"
  LIMIT 1
)) END AS data FROM (SELECT "public"."best_match"() AS v OFFSET 0) AS __fn
-- args: null

-- field: matchList
SELECT CASE WHEN __fn.v IS NULL THEN NULL ELSE (SELECT coalesce(json_agg(CASE WHEN ((__fn.v)[__e_1.o])::text IS NULL THEN NULL ELSE json_build_object('score', ((__fn.v)[__e_1.o])."score", 'post', (
  SELECT json_build_object('title', __t_2."title") AS data
  FROM "public"."posts" AS __t_2
  WHERE __t_2."id" = ((__fn.v)[__e_1.o])."post_id"
  LIMIT 1
)) END ORDER BY __e_1.o), '[]'::json) FROM (SELECT generate_subscripts(__fn.v, 1) AS o) AS __e_1) END AS data FROM (SELECT "public"."match_list"() AS v OFFSET 0) AS __fn
-- args: null

-- field: postById
SELECT json_build_object('title', __t_1."title", 'closest', (SELECT CASE WHEN (__c_2.v)::text IS NULL THEN NULL ELSE json_build_object('post', (
  SELECT json_build_object('title', __t_3."title") AS data
  FROM "public"."posts" AS __t_3
  WHERE __t_3."id" = (__c_2.v)."post_id"
  LIMIT 1
)) END FROM (SELECT "public"."posts_closest"("p" => ROW(__t_1."id", __t_1."author_id", __t_1."title", __t_1."body", __t_1."published")::"public"."posts") AS v OFFSET 0) AS __c_2)) AS data
FROM "public"."posts" AS __t_1
WHERE __t_1."id" = $1
LIMIT 1
-- args: [1]

-- field: matchGroup
SELECT CASE WHEN (__fn.v)::text IS NULL THEN NULL ELSE json_build_object('label', (__fn.v)."label", 'best', CASE WHEN ((__fn.v)."best")::text IS NULL THEN NULL ELSE json_build_object('post', (
  SELECT json_build_object('title', __t_1."title") AS data
  FROM "public"."posts" AS __t_1
  WHERE __t_1."id" = ((__fn.v)."best")."post_id"
  LIMIT 1
)) END) END AS data FROM (SELECT "public"."match_group"() AS v OFFSET 0) AS __fn
-- args: null

