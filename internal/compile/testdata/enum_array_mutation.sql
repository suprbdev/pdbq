-- field: createUser
WITH __mut AS (
  INSERT INTO "public"."users" ("email", "moods")
  VALUES ($1, $2::text[]::"public"."mood"[])
  RETURNING "moods"
)
SELECT json_build_object('user', json_build_object('moods', CASE WHEN __t_1."moods" IS NULL THEN NULL ELSE (SELECT coalesce(json_agg(CASE (__t_1."moods")[__m_2.o] WHEN 'happy' THEN 'HAPPY' WHEN 'ok' THEN 'OK' WHEN 'sad' THEN 'SAD' END ORDER BY __m_2.o), '[]'::json) FROM (SELECT generate_subscripts(__t_1."moods", 1) AS o) AS __m_2) END)) AS data
FROM __mut AS __t_1
-- args: ["a@example.com",["happy","sad"]]

