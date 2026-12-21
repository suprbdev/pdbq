-- field: bestMood
SELECT to_json(CASE __fn.v WHEN 'happy' THEN 'HAPPY' WHEN 'ok' THEN 'OK' WHEN 'sad' THEN 'SAD' END) AS data FROM (SELECT "public"."best_mood"() AS v OFFSET 0) AS __fn
-- args: null

-- field: allMoods
SELECT CASE WHEN __fn.v IS NULL THEN NULL ELSE (SELECT coalesce(json_agg(CASE (__fn.v)[__m_1.o] WHEN 'happy' THEN 'HAPPY' WHEN 'ok' THEN 'OK' WHEN 'sad' THEN 'SAD' END ORDER BY __m_1.o), '[]'::json) FROM (SELECT generate_subscripts(__fn.v, 1) AS o) AS __m_1) END AS data FROM (SELECT "public"."all_moods"() AS v OFFSET 0) AS __fn
-- args: null

-- field: moodMoods
SELECT coalesce(json_agg(CASE WHEN __v.n > 100 THEN '{  "pdbqCut":true  }'::json ELSE to_json(to_json(CASE __v.v WHEN 'happy' THEN 'HAPPY' WHEN 'ok' THEN 'OK' WHEN 'sad' THEN 'SAD' END)) END), '[]'::json) AS data
FROM (
  SELECT v, row_number() OVER () AS n
  FROM "public"."mood_moods"() AS __v(v)
  LIMIT 101
) AS __v
-- args: null

-- field: describeMood
SELECT to_json(__fn.v) AS data FROM (SELECT "public"."describe_mood"("m" => $1::"public"."mood") AS v OFFSET 0) AS __fn
-- args: ["happy"]

