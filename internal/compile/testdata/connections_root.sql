-- field: searchPosts
SELECT json_build_object('nodes', coalesce(json_agg(__s_4.ndata ORDER BY __s_4.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id", 'title', __t_1."title", 'userByAuthorId', __l_3.data) AS ndata, __t_1.__rn
  FROM (
    SELECT __t_1."id", __t_1."author_id", __t_1."title", row_number() OVER () AS __rn
    FROM "public"."search_posts"("term" => $1::"pg_catalog"."text") AS __t_1
    LIMIT 6
    OFFSET $2::bigint
  ) AS __t_1
  LEFT JOIN LATERAL (
    SELECT json_build_object('email', __t_2."email") AS data
    FROM "public"."users" AS __t_2
    WHERE __t_2."id" = __t_1."author_id"
    LIMIT 1
  ) AS __l_3 ON true
) AS __s_4
GROUP BY ()
-- args: ["graphql",2]

-- field: searchPosts
SELECT json_build_object('edges', coalesce(json_agg(json_build_object('cursor', encode(convert_to('o:' || __s_2.__rn::text, 'UTF8'), 'base64'), 'node', __s_2.edata) ORDER BY __s_2.__rn ASC) FILTER (WHERE __s_2.__rn <= $4), '[]'::json), 'pageInfo', json_build_object('hasNextPage', ((count(*) + $3::bigint) > $4), 'hasPreviousPage', true, 'startCursor', (json_agg(encode(convert_to('o:' || __s_2.__rn::text, 'UTF8'), 'base64') ORDER BY __s_2.__rn ASC) FILTER (WHERE __s_2.__rn <= $4))->0, 'endCursor', (json_agg(encode(convert_to('o:' || __s_2.__rn::text, 'UTF8'), 'base64') ORDER BY __s_2.__rn ASC) FILTER (WHERE __s_2.__rn <= $4))->-1)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS edata, __t_1.__rn
  FROM (
    SELECT __t_1."id", row_number() OVER () AS __rn
    FROM "public"."search_posts"("term" => $1::"pg_catalog"."text") AS __t_1
    WHERE __t_1."author_id" = $2
    LIMIT 7
    OFFSET $3::bigint
  ) AS __t_1
) AS __s_2
GROUP BY ()
-- args: ["graphql",1,8,14]

-- field: searchPosts
WITH __f_1 AS MATERIALIZED (
  SELECT * FROM "public"."search_posts"("term" => $1::"pg_catalog"."text")
)
SELECT json_build_object('totalCount', (SELECT count(*) FROM __f_1 AS __c_4
WHERE __c_4."title" IS NOT NULL)::int, 'nodes', coalesce(json_agg(__s_3.ndata ORDER BY __s_3.__rn ASC), '[]'::json), 'aggregates', (SELECT json_build_object('max', json_build_object('id', max(__a_5."id")), 'distinctCount', json_build_object('id', (count(DISTINCT __a_5."id"))::text)) FROM __f_1 AS __a_5
WHERE __a_5."title" IS NOT NULL)) AS data
FROM (
  SELECT json_build_object('id', __t_2."id") AS ndata, row_number() OVER () AS __rn
  FROM __f_1 AS __t_2
  WHERE __t_2."title" IS NOT NULL
  LIMIT 100
) AS __s_3
GROUP BY ()
-- args: ["graphql"]

-- field: searchPosts
-- error: compile: cursor is not one of field searchPosts

-- field: searchPosts
-- error: compile: first 101 exceeds the maximum page size of 100

