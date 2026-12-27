-- field: allRoomBookings
SELECT json_build_object('nodes', coalesce(json_agg(__s_2.ndata ORDER BY __s_2.__rn ASC), '[]'::json)) AS data
FROM (
  SELECT json_build_object('roomId', __t_1."room_id") AS ndata, row_number() OVER (ORDER BY __t_1."room_id" DESC, __t_1."valid_at" DESC) AS __rn
  FROM "public"."room_bookings" AS __t_1
  ORDER BY __t_1."room_id" DESC, __t_1."valid_at" DESC
  LIMIT 2
) AS __s_2
GROUP BY ()
-- args: null

