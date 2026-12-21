-- field: allUsersList
SELECT coalesce(json_agg(__s_13.data ORDER BY __s_13.__rn ASC), '[]'::json) AS data
FROM (
  SELECT json_build_object('email', __t_1."email", 'postsByAuthorIdList', __l_6.data, 'postsByAuthorId', __l_12.data) AS data, __t_1.__rn
  FROM (
    SELECT __t_1."id", __t_1."email", row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
    FROM "public"."users" AS __t_1
    ORDER BY __t_1."id" ASC
    LIMIT 2
  ) AS __t_1
  LEFT JOIN LATERAL (
    SELECT coalesce(json_agg(CASE WHEN __s_5.__rn > (100 + $1::bigint) THEN '{  "pdbqCut":true  }'::json ELSE __s_5.data END ORDER BY __s_5.__rn ASC), '[]'::json) AS data
    FROM (
      SELECT json_build_object('title', __t_2."title", 'userByAuthorId', __l_4.data) AS data, __t_2.__rn
      FROM (
        SELECT __t_2."author_id", __t_2."title", row_number() OVER (ORDER BY __t_2."title" ASC, __t_2."id" ASC) AS __rn
        FROM "public"."posts" AS __t_2
        WHERE __t_2."author_id" = __t_1."id"
        ORDER BY __t_2."title" ASC, __t_2."id" ASC
        LIMIT 101
        OFFSET $1::bigint
      ) AS __t_2
      LEFT JOIN LATERAL (
        SELECT json_build_object('id', __t_3."id") AS data
        FROM "public"."users" AS __t_3
        WHERE __t_3."id" = __t_2."author_id"
        LIMIT 1
      ) AS __l_4 ON true
    ) AS __s_5
  ) AS __l_6 ON true
  LEFT JOIN LATERAL (
    SELECT json_build_object('nodes', coalesce(json_agg(__s_11.ndata ORDER BY __s_11.__rn ASC) FILTER (WHERE __s_11.__rn <= $2), '[]'::json)) AS data
    FROM (
      SELECT json_build_object('commentsByPostIdList', __l_10.data) AS ndata, __t_7.__rn
      FROM (
        SELECT __t_7."id", row_number() OVER (ORDER BY __t_7."id" ASC) AS __rn
        FROM "public"."posts" AS __t_7
        WHERE __t_7."author_id" = __t_1."id"
        ORDER BY __t_7."id" ASC
        LIMIT 2
      ) AS __t_7
      LEFT JOIN LATERAL (
        SELECT coalesce(json_agg(__s_9.data ORDER BY __s_9.__rn ASC), '[]'::json) AS data
        FROM (
          SELECT json_build_object('body', __t_8."body") AS data, row_number() OVER (ORDER BY __t_8."id" ASC) AS __rn
          FROM "public"."comments" AS __t_8
          WHERE __t_8."post_id" = __t_7."id"
          ORDER BY __t_8."id" ASC
          LIMIT 5
        ) AS __s_9
      ) AS __l_10 ON true
    ) AS __s_11
    GROUP BY ()
  ) AS __l_12 ON true
) AS __s_13
-- args: [1,1]

