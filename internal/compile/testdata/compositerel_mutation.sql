-- field: recordMatch
SELECT json_build_object('postMatch', CASE WHEN (__fn.v)::text IS NULL THEN NULL ELSE json_build_object('postId', (__fn.v)."post_id", 'score', (__fn.v)."score") END) AS data
FROM (SELECT "public"."record_match"("post_id" => $1::"pg_catalog"."int4") AS v) AS __fn
-- args: [1]

-- field: recordMatch
SELECT coalesce(json_agg(json_build_array(__t_1."v"::text)), '[]'::json) AS data
FROM (SELECT "public"."record_match"("post_id" => $1::"pg_catalog"."int4") AS "v") AS __t_1
-- args: [1]
-- then:
SELECT json_build_object('clientMutationId', NULL::text, 'postMatch', CASE WHEN (__t_1."v")::text IS NULL THEN NULL ELSE json_build_object('score', (__t_1."v")."score", 'post', (
  SELECT json_build_object('title', __t_3."title") AS data
  FROM "public"."posts" AS __t_3
  WHERE __t_3."id" = (__t_1."v")."post_id"
  LIMIT 1
)) END) AS data
FROM json_array_elements($1::json) AS __r_2(v)
CROSS JOIN LATERAL (SELECT (__r_2.v->>0)::"public"."post_match" AS "v" OFFSET 0) AS __t_1
-- args: []

-- field: recordMatches
SELECT coalesce(json_agg(json_build_array(__t_1."v"::text)), '[]'::json) AS data
FROM (SELECT "public"."record_matches"() AS "v" LIMIT 101) AS __t_1
-- args: null
-- then:
SELECT json_build_object('postMatches', (SELECT coalesce(json_agg(CASE WHEN __s_4.n > 100 THEN '{  "pdbqCut":true  }'::json ELSE __s_4.data END ORDER BY __s_4.n), '[]'::json) FROM (
  SELECT CASE WHEN (__t_1."v")::text IS NULL THEN NULL ELSE json_build_object('score', (__t_1."v")."score", 'post', (
    SELECT json_build_object('title', __t_2."title") AS data
    FROM "public"."posts" AS __t_2
    WHERE __t_2."id" = (__t_1."v")."post_id"
    LIMIT 1
  )) END AS data, __r_3.n
  FROM json_array_elements($1::json) WITH ORDINALITY AS __r_3(v, n)
  CROSS JOIN LATERAL (SELECT (__r_3.v->>0)::"public"."post_match" AS "v" OFFSET 0) AS __t_1
) AS __s_4)) AS data
-- args: []

-- field: recordOut
SELECT coalesce(json_agg(json_build_array(__t_1."n"::text, __t_1."hit"::text)), '[]'::json) AS data
FROM "public"."record_out"() AS __t_1
-- args: null
-- then:
SELECT json_build_object('result', CASE WHEN __t_1 IS NULL THEN NULL ELSE json_build_object('n', __t_1."n", 'hit', CASE WHEN (__t_1."hit")::text IS NULL THEN NULL ELSE json_build_object('post', (
  SELECT json_build_object('title', __t_3."title") AS data
  FROM "public"."posts" AS __t_3
  WHERE __t_3."id" = (__t_1."hit")."post_id"
  LIMIT 1
)) END) END) AS data
FROM json_array_elements($1::json) AS __r_2(v)
CROSS JOIN LATERAL (SELECT (__r_2.v->>0)::"pg_catalog"."int4" AS "n", (__r_2.v->>1)::"public"."post_match" AS "hit" OFFSET 0) AS __t_1
-- args: []

