-- One row per category a board can use (see refresh_category_rotation.sql)
create table if not exists category_rotation (
	category text not null,
	air_date text not null,
	round int not null,
	media boolean not null default false,
	last_used_at timestamptz,
	primary key (category, air_date, round)
);
-- Boards fetch their clues by category; without this each fetch scans every clue
create index if not exists jeopardy_clues_category_idx on jeopardy_clues (category, air_date, round);
