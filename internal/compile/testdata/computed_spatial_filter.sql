-- field: allPlaces
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC) FILTER (WHERE __s_2.__rn <= $6), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."places" AS __t_1
  WHERE ST_Intersects("public"."places_buffered"(ROW(__t_1."id", __t_1."owner_id", __t_1."name", __t_1."location", __t_1."area")::"public"."places"), CASE WHEN left($1, 1) = '{' THEN ST_GeomFromGeoJSON($1) ELSE ST_GeomFromEWKT($1) END) AND "public"."places_buffered"(ROW(__t_1."id", __t_1."owner_id", __t_1."name", __t_1."location", __t_1."area")::"public"."places") IS NOT NULL AND __t_1."location" && ST_MakeEnvelope($2, $3, $4, $5, 4326)
  ORDER BY __t_1."id" ASC
  LIMIT 101
) AS __s_2
GROUP BY ()
-- args: ["{\"coordinates\":[-0.128,51.508],\"type\":\"Point\"}",-1,51,1,52,100]

-- field: allPlaces
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC) FILTER (WHERE __s_2.__rn <= $4), '[]'::json)) AS data
FROM (
  SELECT json_build_object('id', __t_1."id") AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."places" AS __t_1
  WHERE ST_DWithin("public"."places_zone"(ROW(__t_1."id", __t_1."owner_id", __t_1."name", __t_1."location", __t_1."area")::"public"."places"), (CASE WHEN left($1, 1) = '{' THEN ST_GeomFromGeoJSON($1) ELSE ST_GeomFromEWKT($1) END)::geography, $2) AND ST_Within("public"."places_zone"(ROW(__t_1."id", __t_1."owner_id", __t_1."name", __t_1."location", __t_1."area")::"public"."places")::geometry, CASE WHEN left($3, 1) = '{' THEN ST_GeomFromGeoJSON($3) ELSE ST_GeomFromEWKT($3) END)
  ORDER BY __t_1."id" ASC
  LIMIT 101
) AS __s_2
GROUP BY ()
-- args: ["{\"coordinates\":[-0.128,51.508],\"type\":\"Point\"}",500,"SRID=4326;POLYGON((-1 51,1 51,1 52,-1 51))",100]

