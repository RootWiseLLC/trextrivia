update category_rotation as cr
set last_used_at = now()
from unnest($1::text[], $2::text[], $3::int[]) as used(category, air_date, round)
where cr.category = used.category and cr.air_date = used.air_date and cr.round = used.round;
