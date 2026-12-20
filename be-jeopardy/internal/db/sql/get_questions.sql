-- Picks the board from category_rotation (filled by refresh_category_rotation.sql,
-- which already drops incomplete categories and ones with picture/audio clues).
-- Each round takes a random pick from its least recently used categories, so no
-- category repeats until the whole pool has been used. The window is 25x the
-- number needed (150 for a 6-category round) so that categories used on the same
-- board don't come back together, and games created at the same time rarely overlap.
-- Categories are marked used when a game starts (mark_categories_used.sql).
with picked as (
	(select category, air_date, round from (
		select category, air_date, round from category_rotation
		where round = 1 and not media
		order by last_used_at asc nulls first, random()
		limit $1 * 25
	) as oldest order by random() limit $1)
	union all
	(select category, air_date, round from (
		select category, air_date, round from category_rotation
		where round = 2 and not media
		order by last_used_at asc nulls first, random()
		limit $2 * 25
	) as oldest order by random() limit $2)
	union all
	(select category, air_date, round from (
		select category, air_date, round from category_rotation
		where round = 3 and not media
		order by last_used_at asc nulls first, random()
		limit 25
	) as oldest order by random() limit 1)
)
-- air_date is in the sort so same-named categories from different episodes stay
-- contiguous instead of interleaving by clue_value.
select jc.round, jc.clue_value, jc.category, jc.comments, jc.answer, jc.question, jc.alternatives, jc.air_date
from jeopardy_clues as jc
join picked as p on jc.category = p.category and jc.air_date = p.air_date and jc.round = p.round
order by jc.round asc, jc.category asc, jc.air_date asc, jc.clue_value asc;
