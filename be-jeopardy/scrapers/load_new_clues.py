"""Load a scraped TSV into jeopardy_clues, adding only games whose air_date the database doesn't have.

Usage:
    [DATABASE_URL=postgresql://...] python load_new_clues.py <tsv> [--dry]

Without DATABASE_URL it connects to the local Docker database (localhost:5434).
--dry does everything, prints what would be added, then rolls back.

New rows go into a temp table first. The cleanup SQL from insert_clues.py, remove_slashes.sql
and add_alternatives.py runs on that table only, then the rows are copied into jeopardy_clues,
all in one transaction. Existing rows, including alternatives learned from disputes, are untouched.
Use this instead of insert_clues.py / add_alternatives.py on a database that already has clues.
"""
import csv
import os
import re
import sys

import psycopg2
from psycopg2.extras import execute_values

BE_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
COLS = ['round', 'clue_value', 'daily_double_value', 'category',
        'comments', 'answer', 'question', 'air_date', 'notes']


def sql_blocks(path):
    return re.findall(r"db\.execute\(\s*'''(.*?)'''", open(path).read(), re.S)


def cleanup_statements():
    sql = [b for b in sql_blocks(f'{BE_DIR}/insert_clues.py') if b.strip().lower().startswith('update')]
    sql += [s for s in open(f'{BE_DIR}/remove_slashes.sql').read().split(';') if 'UPDATE' in s]
    sql += [b for b in sql_blocks(f'{BE_DIR}/add_alternatives.py') if b.strip().lower().startswith('update')]
    return [s.replace('jeopardy_clues', 'staging') for s in sql]


def main():
    args = [a for a in sys.argv[1:] if not a.startswith('--')]
    if len(args) != 1:
        sys.exit(__doc__)
    tsv, dry = args[0], '--dry' in sys.argv

    url = os.getenv('DATABASE_URL')
    conn = psycopg2.connect(url) if url else psycopg2.connect(
        dbname='postgres', user='postgres', password='postgres', host='localhost', port='5434')
    db = conn.cursor()

    db.execute('select distinct air_date from jeopardy_clues')
    existing = {r[0] for r in db.fetchall()}
    with open(tsv) as f:
        rows = [[r[k] for k in COLS] for r in csv.DictReader(f, delimiter='\t')
                if r['air_date'] not in existing]
    print(f'{len(rows)} clues from {len({r[7] for r in rows})} new air dates')
    if not rows:
        return

    db.execute('create temp table staging (like jeopardy_clues)')
    execute_values(db, f'insert into staging ({", ".join(COLS)}) values %s', rows, page_size=2000)
    stmts = cleanup_statements()
    for s in stmts:
        db.execute(s)
    db.execute("select count(*) filter (where notes = 'media'), min(air_date), max(air_date) from staging")
    media, lo, hi = db.fetchone()
    print(f'ran {len(stmts)} cleanup statements; {media} media clues; air dates {lo} .. {hi}')

    db.execute('insert into jeopardy_clues select * from staging')
    print(f'inserted {db.rowcount}')
    if dry:
        conn.rollback()
        print('dry run: rolled back, nothing saved')
    else:
        conn.commit()
        print('committed')


if __name__ == '__main__':
    main()
