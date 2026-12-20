package jeopardy

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/agnivade/levenshtein"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/db"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/log"
)

const (
	numCategories = 6
	numQuestions  = 5
)

type (
	Category struct {
		Title     string      `json:"title"`
		Questions []*Question `json:"questions"`
	}

	Answer struct {
		Player      GamePlayer `json:"player"`
		Answer      string     `json:"answer"`
		Correct     bool       `json:"correct"`
		HasDisputed bool       `json:"hasDisputed"`
		Overturned  bool       `json:"overturned"`
		Bot         bool       `json:"bot"`
	}

	Question struct {
		db.Question
		CanChoose   bool `json:"canChoose"`
		DailyDouble bool `json:"-"`

		Answers     []*Answer `json:"answers"`
		CurAns      *Answer   `json:"curAns"`
		CurDisputed *Answer   `json:"curDisputed"`
	}
)

func (q *Question) checkAnswer(ans string) bool {
	ans = strings.ToLower(ans)
	for _, corr := range q.Alternatives {
		if closeEnough(ans, strings.ToLower(corr)) {
			return true
		}
		// For a person's name, the surname alone also counts.
		for _, form := range surnameForms(corr, q.Clue) {
			if closeEnough(ans, strings.ToLower(form)) {
				return true
			}
		}
	}
	return false
}

// closeEnough allows more typos the longer the correct answer is.
func closeEnough(ans, corr string) bool {
	dist := levenshtein.ComputeDistance(ans, corr)
	switch n := len(corr); {
	case n <= 5:
		return dist == 0
	case n <= 7:
		return dist <= 1
	case n <= 9:
		return dist <= 2
	case n <= 12:
		return dist <= 3
	case n <= 15:
		return dist <= 4
	default:
		return dist <= 5
	}
}

func (q *Question) equal(q0 *Question) bool {
	return q.Clue == q0.Clue && q.Answer == q0.Answer
}

func (g *Game) setQuestions(ctx context.Context) error {
	g.FirstRound = []Category{}
	g.SecondRound = []Category{}
	g.FinalQuestion = &Question{}
	g.CurQuestion = &Question{}
	g.OfficialAnswer = ""

	questions := []db.Question{}

	categories := append(g.FirstRoundCategories, g.SecondRoundCategories...)
	for _, category := range categories {
		categoryQuestions, err := g.jeopardyDB.GetCategoryQuestions(ctx, category)
		if err != nil {
			return err
		}
		questions = append(questions, categoryQuestions...)
	}

	randomQuestions, err := g.jeopardyDB.GetQuestions(ctx, 6-len(g.FirstRoundCategories), 6-len(g.SecondRoundCategories))
	if err != nil {
		return err
	}
	questions = append(questions, randomQuestions...)

	// Questions come back grouped by category, but a category can return more or
	// fewer than numQuestions rows. Chunking blindly every numQuestions rows shifts
	// every later category, which puts the wrong title above a column of clues, so
	// group on the category the question actually belongs to instead.
	category := Category{}
	flush := func() {
		if len(category.Questions) == numQuestions {
			if category.Questions[0].Round == 1 {
				g.FirstRound = append(g.FirstRound, category)
			} else {
				g.SecondRound = append(g.SecondRound, category)
			}
		}
		category = Category{}
	}
	for _, q := range questions {
		question := &Question{Question: q}
		if question.Round == 3 {
			g.FinalQuestion = question
			continue
		}
		question.CanChoose = true
		startsNewCategory := len(category.Questions) == numQuestions ||
			(len(category.Questions) > 0 && category.Title != question.Category)
		if startsNewCategory {
			flush()
		}
		category.Title = question.Category
		category.Questions = append(category.Questions, question)
	}
	flush()

	if len(g.FirstRound) < numCategories {
		return fmt.Errorf("only got %d complete first round categories, need %d", len(g.FirstRound), numCategories)
	}
	if g.FullGame && len(g.SecondRound) < numCategories {
		return fmt.Errorf("only got %d complete second round categories, need %d", len(g.SecondRound), numCategories)
	}
	g.FirstRound = g.FirstRound[:numCategories]
	if len(g.SecondRound) >= numCategories {
		g.SecondRound = g.SecondRound[:numCategories]
	}

	g.setDailyDoubles()

	return nil
}

func (g *Game) setDailyDoubles() {
	// based on daily_double_occurrence_bounds.sql
	if len(g.FirstRound) == numCategories {
		g.setFirstRoundDailyDouble()
	}
	if len(g.SecondRound) == numCategories {
		g.setSecondRoundDailyDouble()
		g.setSecondRoundDailyDouble()
	}
}

func (g *Game) setFirstRoundDailyDouble() {
	tIdx := rand.IntN(numCategories)
	qIdx := 0
	num := rand.IntN(10000)
	if num < 15 {
		qIdx = 0
	} else if num < 1150 {
		qIdx = 1
	} else if num < 3916 {
		qIdx = 2
	} else if num < 7409 {
		qIdx = 3
	} else {
		qIdx = 4
	}
	g.FirstRound[tIdx].Questions[qIdx].DailyDouble = true
}

func (g *Game) setSecondRoundDailyDouble() {
	tIdx := rand.IntN(numCategories)
	qIdx := 0
	num := rand.IntN(10000)
	if num < 15 {
		qIdx = 0
	} else if num < 1524 {
		qIdx = 1
	} else if num < 4682 {
		qIdx = 2
	} else if num < 8220 {
		qIdx = 3
	} else {
		qIdx = 4
	}
	g.SecondRound[tIdx].Questions[qIdx].DailyDouble = true
}

func (g *Game) firstAvailableQuestion() (int, int) {
	curRound := g.FirstRound
	if g.Round == SecondRound {
		curRound = g.SecondRound
	}
	for valIdx := 0; valIdx < numQuestions; valIdx++ {
		for catIdx := 0; catIdx < numCategories; catIdx++ {
			if curRound[catIdx].Questions[valIdx].CanChoose {
				return catIdx, valIdx
			}
		}

	}
	return -1, -1
}

func (g *Game) nextQuestionInCategory() (int, int) {
	curRound := g.FirstRound
	if g.Round == SecondRound {
		curRound = g.SecondRound
	}
	for catIdx, category := range curRound {
		if category.Title == g.CurQuestion.Category {
			for valIdx, question := range category.Questions {
				if question.CanChoose {
					return catIdx, valIdx
				}
			}
		}
	}
	return g.firstAvailableQuestion()
}

func (g *Game) disableQuestion() {
	for i, category := range g.FirstRound {
		for j, q := range category.Questions {
			if q.equal(g.CurQuestion) {
				g.FirstRound[i].Questions[j].CanChoose = false
			}
		}
	}
	for i, category := range g.SecondRound {
		for j, q := range category.Questions {
			if q.equal(g.CurQuestion) {
				g.SecondRound[i].Questions[j].CanChoose = false
			}
		}
	}
}

// usedCategories lists the board's categories and the Final, for the rotation
func (g *Game) usedCategories() []db.Category {
	used := []db.Category{}
	rounds := [][]Category{g.FirstRound}
	if g.FullGame {
		rounds = append(rounds, g.SecondRound)
	}
	for _, round := range rounds {
		for _, c := range round {
			if len(c.Questions) == 0 {
				continue
			}
			q := c.Questions[0]
			used = append(used, db.Category{Name: q.Category, Round: q.Round, AirDate: q.AirDate})
		}
	}
	if g.FinalQuestion != nil && g.FinalQuestion.Category != "" {
		f := g.FinalQuestion
		used = append(used, db.Category{Name: f.Category, Round: f.Round, AirDate: f.AirDate})
	}
	return used
}

// markCategoriesUsed moves this game's categories to the back of the rotation.
// It runs when the game starts, so games that are created and abandoned don't
// use up categories. A failure only means these categories may come up sooner.
func (g *Game) markCategoriesUsed() {
	used := g.usedCategories()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := g.jeopardyDB.MarkCategoriesUsed(ctx, used); err != nil {
			log.Errorf("Error marking categories used for game %s: %s", g.Name, err.Error())
		}
	}()
}
