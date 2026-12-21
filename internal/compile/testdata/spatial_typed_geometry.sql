-- field: allPlaces
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('location', (SELECT CASE WHEN json_array_length(__geo.j->'coordinates') = 0 THEN NULL ELSE json_build_object('__typename', 'GeometryPoint', 'x', __geo.j->'coordinates'->0, 'y', __geo.j->'coordinates'->1, 'srid', __geo.srid, 'geojson', __geo.j) END FROM (SELECT ST_AsGeoJSON(__geo_v.g)::json AS j, ST_SRID(__geo_v.g) AS srid FROM (SELECT __t_1."location" AS g OFFSET 0) AS __geo_v OFFSET 0) AS __geo WHERE __geo.j IS NOT NULL), 'projected', (SELECT CASE WHEN json_array_length(__geo.j->'coordinates') = 0 THEN NULL ELSE json_build_object('x', __geo.j->'coordinates'->0, 'y', __geo.j->'coordinates'->1, 'srid', __geo.srid) END FROM (SELECT ST_AsGeoJSON(__geo_v.g)::json AS j, ST_SRID(__geo_v.g) AS srid FROM (SELECT ST_Transform(ST_SimplifyPreserveTopology(__t_1."location", $1), 3857) AS g OFFSET 0) AS __geo_v OFFSET 0) AS __geo WHERE __geo.j IS NOT NULL)) AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."places" AS __t_1
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: [0.5]

-- field: allPlaces
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('area', (SELECT CASE WHEN (__geo.j->>'type') IN ('Point', 'LineString', 'Polygon', 'MultiPoint', 'MultiLineString', 'MultiPolygon', 'GeometryCollection') THEN CASE WHEN 'Geography' || (__geo.j->>'type') || __geo.dims IN ('GeographyPoint', 'GeographyPointM', 'GeographyPointZ', 'GeographyPointZM') THEN CASE WHEN json_array_length(__geo.j->'coordinates') = 0 THEN NULL ELSE json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims, 'srid', __geo.srid, 'geojson', __geo.j) END ELSE json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims, 'srid', __geo.srid, 'geojson', __geo.j) END END FROM (SELECT ST_AsGeoJSON(__geo_v.g)::json AS j, ST_SRID(__geo_v.g) AS srid, CASE ST_Zmflag(__geo_v.g::geometry) WHEN 1 THEN 'M' WHEN 2 THEN 'Z' WHEN 3 THEN 'ZM' ELSE '' END AS dims FROM (SELECT __t_1."area" AS g OFFSET 0) AS __geo_v OFFSET 0) AS __geo WHERE __geo.j IS NOT NULL)) AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."places" AS __t_1
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: null

-- field: allPlaces
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('area', (SELECT CASE WHEN (__geo.j->>'type') IN ('Point', 'LineString', 'Polygon', 'MultiPoint', 'MultiLineString', 'MultiPolygon', 'GeometryCollection') THEN CASE WHEN 'Geography' || (__geo.j->>'type') || __geo.dims IN ('GeographyPoint') THEN CASE WHEN json_array_length(__geo.j->'coordinates') = 0 THEN NULL ELSE json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims, 'longitude', __geo.j->'coordinates'->0, 'latitude', __geo.j->'coordinates'->1) END WHEN 'Geography' || (__geo.j->>'type') || __geo.dims IN ('GeographyLineString', 'GeographyMultiPoint') THEN json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims, 'points', (SELECT coalesce(json_agg(CASE WHEN json_array_length(__geo_3.v) = 0 THEN NULL ELSE json_build_object('longitude', __geo_3.v->0, 'latitude', __geo_3.v->1) END ORDER BY __geo_3.i), '[]'::json) FROM json_array_elements(__geo.j->'coordinates') WITH ORDINALITY AS __geo_3(v, i))) WHEN 'Geography' || (__geo.j->>'type') || __geo.dims IN ('GeographyPolygon') THEN json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims, 'exterior', CASE WHEN __geo.j->'coordinates'->0 IS NULL THEN NULL ELSE json_build_object('points', (SELECT coalesce(json_agg(CASE WHEN json_array_length(__geo_4.v) = 0 THEN NULL ELSE json_build_object('longitude', __geo_4.v->0, 'latitude', __geo_4.v->1) END ORDER BY __geo_4.i), '[]'::json) FROM json_array_elements(__geo.j->'coordinates'->0) WITH ORDINALITY AS __geo_4(v, i))) END, 'interiors', (SELECT coalesce(json_agg(json_build_object('points', (SELECT coalesce(json_agg(CASE WHEN json_array_length(__geo_4.v) = 0 THEN NULL ELSE json_build_object('longitude', __geo_4.v->0, 'latitude', __geo_4.v->1) END ORDER BY __geo_4.i), '[]'::json) FROM json_array_elements(__geo_3.v) WITH ORDINALITY AS __geo_4(v, i))) ORDER BY __geo_3.i), '[]'::json) FROM json_array_elements(__geo.j->'coordinates') WITH ORDINALITY AS __geo_3(v, i) WHERE __geo_3.i > 1)) WHEN 'Geography' || (__geo.j->>'type') || __geo.dims IN ('GeographyGeometryCollection') THEN json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims, 'geometries', (SELECT coalesce(json_agg(CASE WHEN (__geo_3.v->>'type') IN ('Point', 'LineString', 'Polygon', 'MultiPoint', 'MultiLineString', 'MultiPolygon', 'GeometryCollection') THEN CASE WHEN 'Geography' || (__geo_3.v->>'type') || __geo.dims IN ('GeographyPoint') THEN CASE WHEN json_array_length(__geo_3.v->'coordinates') = 0 THEN NULL ELSE json_build_object('__typename', 'Geography' || (__geo_3.v->>'type') || __geo.dims, 'longitude', __geo_3.v->'coordinates'->0) END ELSE json_build_object('__typename', 'Geography' || (__geo_3.v->>'type') || __geo.dims) END END ORDER BY __geo_3.i), '[]'::json) FROM json_array_elements(__geo.j->'geometries') WITH ORDINALITY AS __geo_3(v, i))) WHEN 'Geography' || (__geo.j->>'type') || __geo.dims IN ('GeographyPointZ') THEN CASE WHEN json_array_length(__geo.j->'coordinates') = 0 THEN NULL ELSE json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims, 'longitude', __geo.j->'coordinates'->0, 'latitude', __geo.j->'coordinates'->1, 'height', __geo.j->'coordinates'->2) END WHEN 'Geography' || (__geo.j->>'type') || __geo.dims IN ('GeographyPointM', 'GeographyPointZM') THEN CASE WHEN json_array_length(__geo.j->'coordinates') = 0 THEN NULL ELSE json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims) END ELSE json_build_object('__typename', 'Geography' || (__geo.j->>'type') || __geo.dims) END END FROM (SELECT ST_AsGeoJSON(__geo_v.g)::json AS j, ST_SRID(__geo_v.g) AS srid, CASE ST_Zmflag(__geo_v.g::geometry) WHEN 1 THEN 'M' WHEN 2 THEN 'Z' WHEN 3 THEN 'ZM' ELSE '' END AS dims FROM (SELECT __t_1."area" AS g OFFSET 0) AS __geo_v OFFSET 0) AS __geo WHERE __geo.j IS NOT NULL)) AS ndata, row_number() OVER (ORDER BY __t_1."id" ASC) AS __rn
  FROM "public"."places" AS __t_1
  ORDER BY __t_1."id" ASC
  LIMIT 100
) AS __s_2
GROUP BY ()
-- args: null

