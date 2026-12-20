-- Rebuilds the list of categories a board can use, keeping each one's last_used_at.
-- A first or second round category needs its five clues at the exact slot values,
-- in a round that has all 30 clues. media is true when any clue needs a picture or
-- audio we don't have ($1 is mediaCluePattern in db.go). Categories that no longer
-- exist in jeopardy_clues are dropped so a board never picks a missing one.
with full_rounds as (
	select air_date, round
	from jeopardy_clues
	where round in (1, 2)
	group by air_date, round
	having count(*) = 30
),
board_categories as (
	select jc.category, jc.air_date, jc.round,
		bool_or(jc.answer ~* $1 or jc.notes = 'media') as media
	from jeopardy_clues as jc
	join full_rounds as fr on jc.air_date = fr.air_date and jc.round = fr.round
	group by jc.category, jc.air_date, jc.round
	having array_agg(jc.clue_value order by jc.clue_value) =
		case when jc.round = 1
			then array[200, 400, 600, 800, 1000]
			else array[400, 800, 1200, 1600, 2000] end
),
final_categories as (
	select category, air_date, round,
		bool_or(answer ~* $1 or notes = 'media') as media
	from jeopardy_clues
	where round = 3
	group by category, air_date, round
),
fresh as (
	select * from board_categories
	union all
	select * from final_categories
),
removed as (
	delete from category_rotation as cr
	where not exists (
		select 1 from fresh as f
		where f.category = cr.category and f.air_date = cr.air_date and f.round = cr.round
	)
)
insert into category_rotation (category, air_date, round, media)
select category, air_date, round, media from fresh
on conflict (category, air_date, round) do update set media = excluded.media;
