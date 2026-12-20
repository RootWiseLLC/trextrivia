package db

import (
	"context"
	_ "embed"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/log"
)

type (
	Question struct {
		Round        int      `json:"round"`
		Value        int      `json:"value"`
		Category     string   `json:"category"`
		Comments     string   `json:"comments"`
		Clue         string   `json:"question"`
		Answer       string   `json:"-"`
		Alternatives []string `json:"-"`
		AirDate      string   `json:"-"`
	}

	Category struct {
		Name    string `json:"category"`
		Round   int    `json:"round"`
		AirDate string `json:"airDate"`
	}

	JeopardyDB struct {
		pool *pgxpool.Pool
	}
)

func NewJeopardyDB(ctx context.Context) (*JeopardyDB, error) {
	return NewJeopardyDBWithMaxConns(ctx, 0)
}

// NewJeopardyDBWithMaxConns caps the pool at maxConns connections, or uses
// pgx's default (the larger of 4 and the CPU count) when maxConns is 0.
func NewJeopardyDBWithMaxConns(ctx context.Context, maxConns int32) (*JeopardyDB, error) {
	poolConfig, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		return &JeopardyDB{}, err
	}
	if maxConns > 0 {
		poolConfig.MaxConns = maxConns
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return &JeopardyDB{}, err
	}
	return &JeopardyDB{pool: pool}, nil
}

func (db *JeopardyDB) Close() {
	db.pool.Close()
}

// mediaCluePattern matches clues that need a picture, video or audio we don't
// have, such as "seen here", "heard here" or a Clue Crew report. Categories with
// any such clue are never served. It also drops some readable clues that use the
// word "here"; that is the accepted cost. Clues the scraper found with a media
// link are stored with notes = 'media' and are dropped as well.
const mediaCluePattern = `(\mhere\M|\mhere's\M|clue crew|on the monitor|you hear\M|this (clip|video|photo|photograph|image|picture|diagram)\M)`

//go:embed sql/create_category_rotation.sql
var createCategoryRotation string

//go:embed sql/refresh_category_rotation.sql
var refreshCategoryRotation string

// RefreshCategoryRotation creates the category_rotation table if needed and
// rebuilds its list of usable categories from jeopardy_clues, keeping when each
// was last used. It reads every clue once, so it runs at server start, not per game.
func (db *JeopardyDB) RefreshCategoryRotation(ctx context.Context) error {
	if _, err := db.pool.Exec(ctx, createCategoryRotation); err != nil {
		return fmt.Errorf("creating category_rotation: %w", err)
	}
	if _, err := db.pool.Exec(ctx, refreshCategoryRotation, mediaCluePattern); err != nil {
		return fmt.Errorf("refreshing category_rotation: %w", err)
	}
	return nil
}

//go:embed sql/mark_categories_used.sql
var markCategoriesUsed string

// MarkCategoriesUsed moves these categories to the back of the rotation
func (db *JeopardyDB) MarkCategoriesUsed(ctx context.Context, categories []Category) error {
	names, airDates, rounds := []string{}, []string{}, []int{}
	for _, c := range categories {
		names = append(names, c.Name)
		airDates = append(airDates, c.AirDate)
		rounds = append(rounds, c.Round)
	}
	_, err := db.pool.Exec(ctx, markCategoriesUsed, names, airDates, rounds)
	return err
}

//go:embed sql/get_questions.sql
var getQuestions string

//go:embed sql/get_questions_fallback.sql
var getQuestionsFallback string

// GetQuestions picks a board from the category rotation. If the rotation table is
// missing or doesn't return a full board (for example, the refresh failed on a
// new database), it falls back to plain random categories so games still start.
func (db *JeopardyDB) GetQuestions(ctx context.Context, frCategories, srCategories int) ([]Question, error) {
	want := (frCategories+srCategories)*5 + 1
	questions, err := db.queryQuestions(ctx, getQuestions, frCategories, srCategories)
	if err == nil && len(questions) >= want {
		return questions, nil
	}
	if err != nil {
		log.Errorf("Category rotation failed, using random categories: %s", err.Error())
	} else {
		log.Errorf("Category rotation returned %d of %d clues, using random categories", len(questions), want)
	}
	return db.queryQuestions(ctx, getQuestionsFallback, frCategories, srCategories, mediaCluePattern)
}

func (db *JeopardyDB) queryQuestions(ctx context.Context, sql string, args ...any) ([]Question, error) {
	rows, err := db.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	questions := []Question{}
	for rows.Next() {
		var q Question
		err := rows.Scan(&q.Round, &q.Value, &q.Category, &q.Comments, &q.Clue, &q.Answer, &q.Alternatives, &q.AirDate)
		if err != nil {
			return nil, err
		}
		questions = append(questions, q)
	}

	return questions, nil
}

//go:embed sql/get_category_questions.sql
var getCategoryQuestions string

func (db *JeopardyDB) GetCategoryQuestions(ctx context.Context, category Category) ([]Question, error) {
	rows, err := db.pool.Query(ctx, getCategoryQuestions, category.Name, category.AirDate, category.Round)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	questions := []Question{}
	for rows.Next() {
		var q Question
		err := rows.Scan(&q.Round, &q.Value, &q.Category, &q.Comments, &q.Clue, &q.Answer, &q.Alternatives, &q.AirDate)
		if err != nil {
			return nil, err
		}
		questions = append(questions, q)
	}

	return questions, nil
}

//go:embed sql/add_alternatives.sql
var addAlternative string

func (db *JeopardyDB) AddAlternative(ctx context.Context, alternative, answer string) error {
	_, err := db.pool.Exec(ctx, addAlternative, alternative, answer)
	return err
}

//go:embed sql/add_incorrect.sql
var addIncorrect string

func (db *JeopardyDB) AddIncorrect(ctx context.Context, incorrect, clue string) error {
	_, err := db.pool.Exec(ctx, addIncorrect, incorrect, clue)
	return err
}

//go:embed sql/search_categories.sql
var searchCategories string

func (db *JeopardyDB) SearchCategories(ctx context.Context, query, start string, secondRound int) ([]Category, error) {
	rows, err := db.pool.Query(ctx, searchCategories, query, secondRound, start, mediaCluePattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	categories := []Category{}
	for rows.Next() {
		var category Category
		if err := rows.Scan(&category.Name, &category.Round, &category.AirDate); err != nil {
			return nil, err
		}
		categories = append(categories, category)
	}

	return categories, nil
}

//go:embed sql/increment_player_games.sql
var incrementPlayerGames string

func (db *JeopardyDB) IncrementPlayerGames(ctx context.Context, email string, win, points, answered, correct int) error {
	_, err := db.pool.Exec(ctx, incrementPlayerGames, email, win, points, answered, correct)
	return err
}
