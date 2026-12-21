-- field: allUsersList
SELECT coalesce(json_agg(CASE WHEN __s_2.__rn > 100 THEN '{  "pdbqCut":true  }'::json ELSE __s_2.data END ORDER BY __s_2.__rn ASC), '[]'::json) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS data, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."users" AS __t_1
  ORDER BY __t_1."id" ASC
  LIMIT 101
) AS __s_2
-- args: null

-- field: allUsersList
SELECT coalesce(json_agg(__s_2.data ORDER BY __s_2.__rn ASC), '[]'::json) AS data
FROM (
  SELECT json_build_object('id', __t_1."id", 'email', __t_1."email") AS data, __t_1.__rn
  FROM (
    SELECT __t_1."id", __t_1."email", row_number() OVER (ORDER BY __t_1."email" DESC, __t_1."id" ASC) AS __rn
    FROM "public"."users" AS __t_1
    WHERE __t_1."email" LIKE $1 AND __t_1."email" = $2
    ORDER BY __t_1."email" DESC, __t_1."id" ASC
    LIMIT 2
    OFFSET $3::bigint
  ) AS __t_1
) AS __s_2
-- args: ["a%","a@example.com",1]

-- field: allPostsList
SELECT coalesce(json_agg(CASE WHEN __s_3.__rn > 100 THEN '{  "pdbqCut":true  }'::json ELSE __s_3.data END ORDER BY __s_3.__rn ASC), '[]'::json) AS data
FROM (
  SELECT json_build_object('title', __t_1."title") AS data, __t_1.__rn
  FROM (
    SELECT __d_2.*, row_number() OVER (ORDER BY __d_2.__rn0) AS __rn
    FROM (
      SELECT DISTINCT ON (__t_1."author_id") __t_1."title", row_number() OVER (ORDER BY __t_1."author_id" DESC, __t_1."id" ASC) AS __rn0
      FROM "public"."posts" AS __t_1
      ORDER BY __t_1."author_id" DESC, __t_1."id" ASC
      LIMIT 101
      OFFSET $1::bigint
    ) AS __d_2
  ) AS __t_1
) AS __s_3
-- args: [3]

-- field: allPostsList
-- error: compile: first 1000000 exceeds the maximum page size of 100

-- field: allPostsList
-- error: compile: first must be >= 0

