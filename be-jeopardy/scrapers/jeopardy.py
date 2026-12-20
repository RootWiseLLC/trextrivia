import argparse
import csv
import re
import time
from datetime import datetime
from pathlib import Path

import requests
from bs4 import BeautifulSoup


def media_note(clue_td):
    """'media' when j-archive links a picture, video or audio file in the clue.
    The game skips categories with such clues (see mediaCluePattern in db.go)."""
    return 'media' if clue_td.find('a', href=True) is not None else ''


SEASON_START = 39
SEASON_END = 43
MAX_GAMES = 0  # total games scraped across all seasons (adjust for testing)

SCRIPT_DIR = Path(__file__).resolve().parent


def parse_games(rows):
    games = []
    for row in rows:
        tds = row.find_all('td')
        if len(tds) != 3:
            continue
        link = tds[0].find('a')
        if not link:
            continue
        games.append(link.get('href'))
    return games


REQUEST_DELAY = 1.5  # seconds between page requests, to be polite to j-archive


def scrape_game(path):
    game_url = f'https://j-archive.com/{path}'
    time.sleep(REQUEST_DELAY)
    resp = requests.get(game_url)
    if resp.status_code != 200:
        print(resp)
        print(f'Failed to fetch the game page: {game_url}')
        return []
    game_soup = BeautifulSoup(resp.text, 'html.parser')
    round_tables = game_soup.find_all('table', class_='round')
    final_tables = game_soup.find_all('table', class_='final_round')
    if len(round_tables) != 2 or len(final_tables) >= 3:
        print(f'Skipping malformed game: {game_url}')
        return []
    air_date = datetime.strptime(game_soup.find(
        id='game_title').text.split(' - ')[1], "%A, %B %d, %Y").strftime("%Y-%m-%d")

    extracted = []
    rnd_num = 1
    for rnd in round_tables:
        categories = [c.text for c in rnd.find_all(
            'td', class_='category_name')]
        category_comments = [c.text for c in rnd.find_all(
            'td', class_='category_comments')]
        if len(categories) != 6 or len(category_comments) != 6:
            print(f'Skipping game with unexpected category count: {game_url}')
            return []
        clues = rnd.find_all('td', class_='clue')
        # The board has one td.clue per cell in row order, including empty cells for
        # clues that were never revealed. Category and value come from the cell's
        # position. Counting only the kept clues shifts every clue after a gap into the
        # wrong category, and reading the value text gives a Daily Double's wager.
        base_value = 200 if rnd_num == 1 else 400
        for idx, clue in enumerate(clues):
            row, col = divmod(idx, 6)
            val = base_value * (row + 1)
            daily_double = False
            dd_val = clue.find('td', class_='clue_value_daily_double')
            if dd_val is not None:
                daily_double = True
                dd_val = int("".join(re.findall(r'\d+', dd_val.text)))
            elif clue.find('td', class_='clue_value') is None:
                continue
            texts = clue.find_all('td', class_='clue_text')
            if len(texts) != 2:
                continue
            answer, question = texts
            extracted.append({
                'round': rnd_num,
                'clue_value': val,
                'daily_double_value': dd_val if daily_double else 0,
                'category': categories[col],
                'comments': category_comments[col],
                'answer': answer.text,
                'question': question.find('em', class_='correct_response').text,
                'air_date': air_date,
                'notes': media_note(answer)
            })
        rnd_num += 1

    for ft in final_tables:
        texts = ft.find_all('td', class_='clue_text')
        if len(texts) != 2:
            continue
        answer, question = texts
        extracted.append({
            'round': 3,
            'clue_value': 0,
            'daily_double_value': 0,
            'category': ft.find('td', class_='category_name').text,
            'comments': ft.find('td', class_='category_comments').text,
            'answer': answer.text,
            'question': question.find('em', class_='correct_response').text,
            'air_date': air_date,
            'notes': media_note(answer)
        })

    print(f'Scraped game {path}')
    return extracted


def scrape_season(season_num, games_needed, collected, games_scraped):
    url = f'https://j-archive.com/showseason.php?season={season_num}'
    response = requests.get(url)
    if response.status_code != 200:
        print(f'Failed to fetch season {season_num}')
        return collected, games_scraped
    soup = BeautifulSoup(response.text, 'html.parser')
    tables = soup.find_all('table')
    if len(tables) != 1:
        print(f'Unexpected layout for season {season_num}, skipping')
        return collected, games_scraped
    rows = tables[0].find_all('tr')
    games = parse_games(rows)
    print(f'Season {season_num}: found {len(games)} games')

    for path in games:
        if games_scraped >= games_needed:
            break
        game_clues = scrape_game(path)
        if not game_clues:
            continue
        collected.extend(game_clues)
        games_scraped += 1
        print(f'Total games scraped: {games_scraped}/{games_needed}')
    return collected, games_scraped


def main():
    parser = argparse.ArgumentParser(description='Scrape j-archive seasons into a TSV.')
    parser.add_argument('--start', type=int, default=SEASON_START, help='first season')
    parser.add_argument('--end', type=int, default=SEASON_END, help='last season (inclusive)')
    parser.add_argument('--max-games', type=int, default=MAX_GAMES, help='0 = no limit')
    parser.add_argument('--out', type=Path, help='output TSV path')
    args = parser.parse_args()
    output_file = args.out or SCRIPT_DIR / f'jeopardy_seasons_{args.start}_{args.end}.tsv'

    games_needed = args.max_games if args.max_games > 0 else float('inf')
    questions = []
    games_scraped = 0

    for season in range(args.start, args.end + 1):
        if games_scraped >= games_needed:
            break
        print(f'--- Scraping season {season} ---')
        questions, games_scraped = scrape_season(
            season, games_needed, questions, games_scraped)

    with open(output_file, 'w') as file:
        csv_writer = csv.writer(file, delimiter='\t')
        headers = ['round', 'clue_value', 'daily_double_value', 'category',
                   'comments', 'answer', 'question', 'air_date', 'notes']
        csv_writer.writerow(headers)
        csv_writer.writerows([q.values() for q in questions])
    print(f'Wrote {len(questions)} clues to {output_file}')


if __name__ == '__main__':
    main()
