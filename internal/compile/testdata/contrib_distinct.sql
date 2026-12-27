-- field: allDocuments
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."documents" AS __t_1
  WHERE (__t_1."attrs" OPERATOR("ext".=) "ext".hstore($1::text[]) AND __t_1."attrs" IS NOT NULL) AND (__t_1."path" OPERATOR("ext".<>) $2::"ext".ltree) IS NOT FALSE AND (__t_1."slug" OPERATOR("ext".<>) $3::"ext".citext) IS NOT FALSE
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: [["color","red"],"top.art","Hello"]

