-- field: createUser
WITH __mut AS (
  INSERT INTO "public"."users" ("email") VALUES ($1) RETURNING "id", "email"
),
__c_1 AS (
  INSERT INTO "public"."profiles" ("bio", "user_id") SELECT $2, __mut."id" FROM __mut RETURNING "user_id", "bio"
),
__vis_3 AS NOT MATERIALIZED (
  SELECT "user_id", "bio" FROM "public"."profiles"
  UNION ALL SELECT "user_id", "bio" FROM __c_1
)
SELECT json_build_object('user', json_build_object('email', __t_1."email", 'profileByUserId', __l_3.data)) AS data
FROM __mut AS __t_1
LEFT JOIN LATERAL (
  SELECT json_build_object('bio', __t_2."bio") AS data
  FROM __vis_3 AS __t_2
  WHERE __t_2."user_id" = __t_1."id"
  LIMIT 1
) AS __l_3 ON true
-- args: ["a@example.com","hi"]

