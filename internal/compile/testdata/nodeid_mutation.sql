-- field: updateUserByNodeId
WITH __mut AS (
  UPDATE "public"."users"
  SET "email" = $1
  WHERE "public"."users"."id" = $2
  RETURNING "id", "email"
)
SELECT json_build_object('user', json_build_object('id', __t_1."id", 'email', __t_1."email")) AS data
FROM __mut AS __t_1
-- args: ["b@example.com","1"]

-- field: updateUserByNodeId
WITH __mut AS (
  SELECT __s."id" FROM "public"."users" AS __s WHERE __s."id" = $1 FOR UPDATE OF __s
),
__c_1 AS (
  INSERT INTO "public"."posts" ("title", "author_id") SELECT $2, __mut."id" FROM __mut RETURNING 1
),
__guard AS MATERIALIZED (
  SELECT (SELECT CASE WHEN count(*) > 0 THEN true ELSE concat('nested_mutations: updateUserByNodeId matched ', count(*), ' rows')::boolean END FROM __mut) AS ok
)
SELECT __guarded.data
FROM __guard
LEFT JOIN LATERAL (
  SELECT json_build_object('user', json_build_object('id', __t_1."id")) AS data
  FROM __mut AS __t_1
) AS __guarded ON true
WHERE __guard.ok
-- args: ["1","new"]

-- field: deleteUserByNodeId
WITH __mut AS (
  DELETE FROM "public"."users"
  WHERE "public"."users"."id" = $1
  RETURNING "id"
)
SELECT json_build_object('clientMutationId', $2::text, 'user', json_build_object('id', __t_1."id")) AS data
FROM __mut AS __t_1
-- args: ["1","c"]

-- field: updateUserByNodeId
-- error: compile: nodeId does not identify a row of type User

-- field: updateUserByNodeId
-- error: compile: nodeId does not identify a row of type User

-- field: deleteUserByNodeId
-- error: compile: nodeId does not identify a row of type User

