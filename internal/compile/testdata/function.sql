-- field: searchPosts
SELECT coalesce(json_agg(CASE WHEN __s_4.n > 100 THEN '{  "pdbqCut":true  }'::json ELSE __s_4.data END), '[]'::json) AS data
FROM (
  SELECT json_build_object('id', __t_1."id", 'title', __t_1."title", 'userByAuthorId', __l_3.data) AS data, row_number() OVER () AS n
  FROM "public"."search_posts"("term" => $1::"pg_catalog"."text") AS __t_1
  LEFT JOIN LATERAL (
    SELECT json_build_object('email', __t_2."email") AS data
    FROM "public"."users" AS __t_2
    WHERE __t_2."id" = __t_1."author_id"
    LIMIT 1
  ) AS __l_3 ON true
  LIMIT 101
) AS __s_4
-- args: ["graphql"]

