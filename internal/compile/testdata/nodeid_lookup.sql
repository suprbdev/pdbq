-- field: userByNodeId
SELECT json_build_object('id', __t_1."id", 'email', __t_1."email") AS data
FROM "public"."users" AS __t_1
WHERE __t_1."id" = $1
LIMIT 1
-- args: ["1"]

-- field: userByNodeId
-- error: compile: nodeId does not identify a row of type User

-- field: userByNodeId
-- error: compile: malformed nodeId

-- field: userByNodeId
-- error: compile: nodeId has 2 key values, want 1

