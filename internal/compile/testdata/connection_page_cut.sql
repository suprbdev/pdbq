-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_7.ndata ORDER BY __s_7.__rn ASC) FILTER (WHERE __s_7.__rn <= $2), '[]'::json), 'pageInfo', json_build_object('hasNextPage', ((count(*) + $1::bigint) > $2))) AS data
FROM (
  SELECT __v_6.*, __t_1.__rn
  FROM (
    SELECT __t_1."id", __t_1."email", row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
    FROM "public"."users" AS __t_1
    ORDER BY __t_1."id" ASC
    LIMIT 3
    OFFSET $1::bigint
  ) AS __t_1
  LEFT JOIN LATERAL (
    SELECT json_build_object('email', __t_1."email", 'postsByAuthorId', __l_4.data) AS ndata, replace(encode(convert_to(jsonb_build_array('User'::text, __t_1."id")::text, 'UTF8'), 'base64'), E'\n', '') AS __cursor
    FROM (SELECT) AS __o_5
    LEFT JOIN LATERAL (
      SELECT json_build_object('nodes', coalesce(json_agg(__s_3.ndata ORDER BY __s_3.__rn ASC), '[]'::json)) AS data
      FROM (
        SELECT json_build_object('title', __t_2."title") AS ndata, row_number() OVER (ORDER BY __t_2."id" ASC) AS __rn
        FROM "public"."posts" AS __t_2
        WHERE __t_2."author_id" = __t_1."id"
        ORDER BY __t_2."id" ASC
        LIMIT 1
      ) AS __s_3
      GROUP BY ()
    ) AS __l_4 ON true
    WHERE __t_1.__rn <= (2 + $1::bigint) OFFSET 0
  ) AS __v_6 ON true
) AS __s_7
GROUP BY ()
-- args: [4,6]

-- field: allPosts
SELECT json_build_object('nodes', coalesce(json_agg(__s_4.ndata ORDER BY __s_4.__rn ASC) FILTER (WHERE __s_4.__rn <= $1), '[]'::json), 'pageInfo', json_build_object('hasNextPage', (count(*) > $1))) AS data
FROM (
  SELECT json_build_object('title', __t_1."title", 'userByAuthorId', __l_3.data) AS ndata, replace(encode(convert_to(jsonb_build_array('Post'::text, __t_1."id")::text, 'UTF8'), 'base64'), E'\n', '') AS __cursor, __t_1.__rn
  FROM (
    SELECT __t_1."id", __t_1."author_id", __t_1."title", row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
    FROM "public"."posts" AS __t_1
    ORDER BY __t_1."id" ASC
    LIMIT 3
  ) AS __t_1
  LEFT JOIN LATERAL (
    SELECT json_build_object('email', __t_2."email") AS data
    FROM "public"."users" AS __t_2
    WHERE __t_2."id" = __t_1."author_id"
    LIMIT 1
  ) AS __l_3 ON true
) AS __s_4
GROUP BY ()
-- args: [2]

-- field: allPosts
SELECT json_build_object('edges', coalesce(json_agg(json_build_object('cursor', __s_3.__cursor, 'node', __s_3.edata) ORDER BY __s_3.__rn DESC) FILTER (WHERE __s_3.__rn <= $2), '[]'::json), 'pageInfo', json_build_object('hasNextPage', false, 'hasPreviousPage', (count(*) > $2), 'startCursor', (json_agg(__s_3.__cursor ORDER BY __s_3.__rn DESC) FILTER (WHERE __s_3.__rn <= $2))->0)) AS data
FROM (
  SELECT __v_2.*, __t_1.__rn
  FROM (
    SELECT __t_1."id", __t_1."author_id", __t_1."title", __t_1."body", __t_1."published", row_number() OVER (ORDER BY __t_1."id" DESC) AS __rn
    FROM "public"."posts" AS __t_1
    ORDER BY __t_1."id" DESC
    LIMIT 3
  ) AS __t_1
  LEFT JOIN LATERAL (
    SELECT json_build_object('excerpt', "public"."posts_excerpt"("p" => ROW(__t_1."id", __t_1."author_id", __t_1."title", __t_1."body", __t_1."published")::"public"."posts", "max_chars" => $1::"pg_catalog"."int4")) AS edata, replace(encode(convert_to(jsonb_build_array('Post'::text, __t_1."id")::text, 'UTF8'), 'base64'), E'\n', '') AS __cursor
    WHERE __t_1.__rn <= 2 OFFSET 0
  ) AS __v_2 ON true
) AS __s_3
GROUP BY ()
-- args: [10,2]

