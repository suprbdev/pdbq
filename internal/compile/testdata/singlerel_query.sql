-- field: allUsers
SELECT json_build_object('nodes', coalesce(json_agg(__s_8.ndata ORDER BY __s_8.__rn ASC) FILTER (WHERE __s_8.__rn <= $2), '[]'::json)) AS data
FROM (
  SELECT json_build_object('email', __t_1."email", 'profileByUserId', __l_5.data) AS ndata, __t_1.__rn
  FROM (
    SELECT __t_1."id", __t_1."email", row_number() OVER (ORDER BY (SELECT __ro."bio" FROM "public"."profiles" AS __ro WHERE __ro."user_id" = __t_1."id" LIMIT 1) DESC NULLS LAST, __t_1."id" ASC) AS __rn
    FROM "public"."users" AS __t_1
    WHERE EXISTS (SELECT 1 FROM "public"."profiles" AS __r_6 WHERE __r_6."user_id" = __t_1."id" AND (__r_6."bio" LIKE $1)) AND EXISTS (SELECT 1 FROM "public"."profiles" AS __r_7 WHERE __r_7."user_id" = __t_1."id")
    ORDER BY (SELECT __ro."bio" FROM "public"."profiles" AS __ro WHERE __ro."user_id" = __t_1."id" LIMIT 1) DESC NULLS LAST, __t_1."id" ASC
    LIMIT 3
  ) AS __t_1
  LEFT JOIN LATERAL (
    SELECT json_build_object('bio', __t_2."bio", 'userByUserId', __l_4.data) AS data
    FROM "public"."profiles" AS __t_2
    LEFT JOIN LATERAL (
      SELECT json_build_object('id', __t_3."id") AS data
      FROM "public"."users" AS __t_3
      WHERE __t_3."id" = __t_2."user_id"
      LIMIT 1
    ) AS __l_4 ON true
    WHERE __t_2."user_id" = __t_1."id"
    LIMIT 1
  ) AS __l_5 ON true
) AS __s_8
GROUP BY ()
-- args: ["a%",2]

