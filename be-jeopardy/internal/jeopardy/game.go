package jeopardy

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/db"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/log"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/socket"
)

type (
	Game struct {
		GameConfig
		GameAnalytics
		GameChannels
		GameTimeouts

		jeopardyDB jeopardyDB

		Name           string       `json:"name"`
		Code           string       `json:"code"`
		State          GameState    `json:"state"`
		Round          RoundState   `json:"round"`
		FirstRound     []Category   `json:"firstRound"`
		SecondRound    []Category   `json:"secondRound"`
		FinalQuestion  *Question    `json:"finalQuestion"`
		CurQuestion    *Question    `json:"curQuestion"`
		OfficialAnswer string       `json:"officialAnswer"`
		Players        []GamePlayer `json:"players"`
		LastToPick     GamePlayer   `json:"lastToPick"`
		AnsCorrectness bool         `json:"ansCorrectness"`
		GuessedWrong   []string     `json:"guessedWrong"`
		Passed         []string     `json:"passed"`
		NumFinalWagers int          `json:"numFinalWagers"`
		FinalWagers    []string     `json:"finalWagers"`
		FinalAnswers   []string     `json:"finalAnswers"`
		Disconnected   bool         `json:"disconnected"`
		Paused         bool         `json:"paused"`
		PausedState    GameState    `json:"pausedState"`
		PausedAt       time.Time    `json:"pausedAt"`
		// Who paused, so only they can resume until PauseLock seconds have passed.
		// Empty when a disconnect paused the game.
		PausedBy     string `json:"pausedBy"`
		PausedByName string `json:"pausedByName"`
		PauseLock    int    `json:"pauseLock"`
		// True during the countdown between someone pressing resume and play restarting
		Resuming        bool `json:"resuming"`
		ResumeCountdown int  `json:"resumeCountdown"`
		DisputePicker  GamePlayer   `json:"disputePicker"`
		Disputers      int          `json:"disputes"`
		NonDisputers   int          `json:"nonDisputes"`
		imgOffset      int

		// Seconds left to look over the round's last clue before the next round
		// starts. Non-zero only while the board is done but the game is still in RecvPick.
		RoundReviewTimeout int `json:"roundReviewTimeout"`

		StartFinalAnswerCountdown bool `json:"startFinalAnswerCountdown"`
		StartFinalWagerCountdown  bool `json:"startFinalWagerCountdown"`
	}

	GameChannels struct {
		msgChan        chan Message
		disconnectChan chan disconnectEvent
		chatChan       chan ChatMessage
		reactChan      chan Reaction

		// Closed when the game is removed. Every loop and every send into the
		// channels above gives up once it is closed, so nothing is left blocked.
		done     chan struct{}
		stopOnce *sync.Once

		// Unix nanoseconds of the last move, chat, reaction or join
		lastActivity *atomic.Int64
	}

	jeopardyDB interface {
		GetQuestions(ctx context.Context, frCategories, srCategories int) ([]db.Question, error)
		GetCategoryQuestions(ctx context.Context, category db.Category) ([]db.Question, error)
		MarkCategoriesUsed(ctx context.Context, categories []db.Category) error
		AddAlternative(ctx context.Context, alternative, answer string) error
		AddIncorrect(ctx context.Context, incorrect, clue string) error
		SaveGameAnalytics(ctx context.Context, gameID uuid.UUID, createdAt int64, fr db.AnalyticsRound, sr db.AnalyticsRound) error
		IncrementPlayerGames(ctx context.Context, email string, wins, points, answers, correct int) error
		Close()
	}

	Message struct {
		Player GamePlayer
		State  GameState `json:"state"`

		CatIdx     int    `json:"catIdx"`
		ValIdx     int    `json:"valIdx"`
		IsPass     bool   `json:"isPass"`
		Answer     string `json:"answer"`
		Confirm    bool   `json:"confirm"`
		Wager      int    `json:"wager"`
		ProtestFor string `json:"protestFor"`

		Pause       int  `json:"pause"` // 1 is pause, -1 is resume
		InitDispute bool `json:"initDispute"`
		Dispute     bool `json:"dispute"`
	}

	Response struct {
		Code      int        `json:"code"`
		Token     string     `json:"token,omitempty"`
		Message   string     `json:"message"`
		Game      *Game      `json:"game,omitempty"`
		CurPlayer GamePlayer `json:"curPlayer,omitempty"`
	}
)

type GameState int

const (
	PreGame GameState = iota
	BoardIntro
	RecvPick
	RecvBuzz
	RecvWager
	RecvAns
	RecvDispute
	PostGame
)

type RoundState int

const (
	FirstRound RoundState = iota
	SecondRound
	FinalRound
)

var maxPlayers = 3

func NewGame(ctx context.Context, db jeopardyDB, config GameConfig) (*Game, error) {
	game := &Game{
		GameConfig: config,
		GameChannels: GameChannels{
			msgChan:        make(chan Message),
			disconnectChan: make(chan disconnectEvent),
			chatChan:       make(chan ChatMessage),
			reactChan:      make(chan Reaction),
			done:           make(chan struct{}),
			stopOnce:       &sync.Once{},
			lastActivity:   &atomic.Int64{},
		},
		GameTimeouts: GameTimeouts{
			cancelBoardIntroTimeout: func() {},
			cancelPickTimeout:       func() {},
			cancelBuzzTimeout:       func() {},
			cancelDisputeTimeout:    func() {},
			cancelResumeTimeout:     func() {},
		},
		jeopardyDB: db,
		State:      PreGame,
		Players:    []GamePlayer{},
		Round:      FirstRound,
		Name:       genGameName(),
		Code:       genGameCode(),
		LastToPick: &Player{},
		imgOffset:  rand.IntN(6),
	}
	if err := game.setQuestions(ctx); err != nil {
		return nil, err
	}
	game.touch()
	game.processMessages()
	game.processChatMessages()
	game.processReactions()
	return game, nil
}

func (g *Game) processMessages() {
	go func() {
		for {
			select {
			case <-g.done:
				g.shutdown()
				return
			case msg := <-g.msgChan:
				g.touch()
				if err := g.processMsg(context.Background(), msg); err != nil {
					log.Errorf("Error processing message: %s", err.Error())
				}
			case ev := <-g.disconnectChan:
				g.touch()
				g.disconnectPlayer(ev.player, ev.conn)
			}
		}
	}()
}

func (g *Game) processChatMessages() {
	go func() {
		for {
			select {
			case <-g.done:
				return
			case msg := <-g.chatChan:
				g.touch()
				for _, p := range g.Players {
					_ = p.sendChatMessage(msg)
				}
			}
		}
	}()
}

func (g *Game) processReactions() {
	go func() {
		for {
			select {
			case <-g.done:
				return
			case msg := <-g.reactChan:
				g.touch()
				for _, p := range g.Players {
					_ = p.sendReaction(msg)
				}
			}
		}
	}()
}

func (g *Game) touch() {
	g.lastActivity.Store(time.Now().UnixNano())
}

func (g *Game) lastActive() time.Time {
	return time.Unix(0, g.lastActivity.Load())
}

// stop marks the game as removed. It is safe to call from any goroutine, any
// number of times; the game's own goroutine does the teardown in shutdown.
func (g *Game) stop() {
	g.stopOnce.Do(func() { close(g.done) })
}

func (g *Game) stopped() bool {
	select {
	case <-g.done:
		return true
	default:
		return false
	}
}

// shutdown runs on the game's goroutine once the game is removed: it cancels
// every timer and closes the sockets of anyone still connected.
func (g *Game) shutdown() {
	g.cancelBoardIntroTimeout()
	g.cancelPickTimeout()
	g.cancelBuzzTimeout()
	g.cancelDisputeTimeout()
	g.cancelResumeTimeout()
	for _, p := range g.Players {
		p.pausePlayer()
		if p.isBot() {
			continue
		}
		p.closeConnections()
	}
	log.Infof("Game %s shut down", g.Name)
}

// The send helpers below return without sending once the game is removed,
// so goroutines reading sockets or running bots never block forever.

func (g *Game) sendMsg(msg Message) {
	select {
	case g.msgChan <- msg:
	case <-g.done:
	}
}

// disconnectEvent names the socket that closed. A player who reconnected has a
// new socket by the time the old one's close arrives; that close is ignored.
type disconnectEvent struct {
	player GamePlayer
	conn   SafeConn
}

func (g *Game) sendDisconnect(p GamePlayer, conn SafeConn) {
	select {
	case g.disconnectChan <- disconnectEvent{player: p, conn: conn}:
	case <-g.done:
	}
}

func (g *Game) sendChat(msg ChatMessage) {
	select {
	case g.chatChan <- msg:
	case <-g.done:
	}
}

func (g *Game) sendReaction(msg Reaction) {
	select {
	case g.reactChan <- msg:
	case <-g.done:
	}
}

func (g *Game) processMsg(ctx context.Context, msg Message) error {
	player := msg.Player
	if g.State != msg.State {
		return nil
	}
	if g.Paused {
		if msg.Pause == -1 {
			g.requestResume(player)
		}
		return nil
	}
	if msg.Pause == 1 {
		if !g.canPause() || player.isBot() {
			return nil
		}
		g.pauseGame(player)
		g.messageAllPlayers("%s paused the game", player.name())
		return nil
	}
	var err error
	switch g.State {
	case RecvPick:
		if msg.InitDispute {
			err = g.initDispute(player)
		} else {
			err = g.processPick(player, msg.CatIdx, msg.ValIdx)
		}
	case RecvBuzz:
		err = g.processBuzz(ctx, player, msg.IsPass)
	case RecvAns:
		err = g.processAnswer(ctx, player, msg.Answer)
	case RecvWager:
		err = g.processWager(player, msg.Wager)
	case RecvDispute:
		err = g.processDispute(ctx, player, msg.Dispute)
	case PostGame:
		err = g.processProtest(player, msg.ProtestFor)
	case PreGame:
		err = fmt.Errorf("received unexpected message")
	}
	return err
}

func (g *Game) processPick(player GamePlayer, catIdx, valIdx int) error {
	if !player.canPick() {
		return fmt.Errorf("player cannot pick")
	}
	if catIdx < 0 || valIdx < 0 || catIdx >= numCategories || valIdx >= numQuestions {
		return fmt.Errorf("invalid question pick")
	}
	g.cancelPickTimeout()
	curRound := g.FirstRound
	if g.Round == SecondRound {
		curRound = g.SecondRound
	}
	curQuestion := curRound[catIdx].Questions[valIdx]
	if !curQuestion.CanChoose {
		return fmt.Errorf("question cannot be chosen")
	}
	g.LastToPick = player
	g.CurQuestion = curQuestion
	g.OfficialAnswer = g.CurQuestion.Answer
	var msg string
	if curQuestion.DailyDouble {
		g.setState(RecvWager, player)
		msg = "Daily Double"
	} else {
		g.setState(RecvBuzz, &Player{})
		msg = "New Question"
	}
	g.messageAllPlayers(msg)
	return nil
}

func (g *Game) processBuzz(ctx context.Context, player GamePlayer, isPass bool) error {
	if !player.canBuzz() {
		return fmt.Errorf("player cannot buzz")
	}
	if isPass {
		g.Passed = append(g.Passed, player.id())
		player.setCanBuzz(false)
		if g.noPlayerCanBuzz() {
			g.cancelBuzzTimeout()
			g.skipQuestion(ctx)
			return nil
		}
		return nil
	}
	g.cancelBuzzTimeout()
	g.setState(RecvAns, player)
	g.messageAllPlayers("Player buzzed")
	return nil
}

func (g *Game) processAnswer(ctx context.Context, player GamePlayer, answer string) error {
	if !player.canAnswer() {
		return fmt.Errorf("player cannot answer")
	}
	player.cancelAnswerTimeout()
	isCorrect := g.CurQuestion.checkAnswer(answer)
	if g.Round == FinalRound {
		return g.processFinalRoundAns(ctx, player, isCorrect, answer)
	}
	g.AnsCorrectness = isCorrect
	g.CurQuestion.CurAns = &Answer{
		Player:  player,
		Answer:  answer,
		Correct: isCorrect,
		Bot:     player.isBot(),
	}
	g.CurQuestion.Answers = append(g.CurQuestion.Answers, g.CurQuestion.CurAns)
	if !isCorrect {
		if err := g.jeopardyDB.AddIncorrect(ctx, g.CurQuestion.CurAns.Answer, g.CurQuestion.Clue); err != nil {
			log.Errorf("Error adding incorrect: %s", err.Error())
		}
	}
	g.CurQuestion.CurAns.Correct = isCorrect
	g.nextQuestion(ctx, g.CurQuestion.CurAns.Player, isCorrect)
	return nil
}

func (g *Game) processDispute(ctx context.Context, player GamePlayer, dispute bool) error {
	if !player.canDispute() {
		return fmt.Errorf("player cannot dispute")
	}
	player.setCanDispute(false)
	if dispute {
		g.Disputers++
	} else {
		g.NonDisputers++
	}
	if g.Disputers < g.acceptMajority() && g.NonDisputers < g.declineMajority() {
		return nil
	}
	g.cancelDisputeTimeout()
	nextPicker := g.DisputePicker
	if g.Disputers >= g.acceptMajority() {
		g.CurQuestion.CurDisputed.Overturned = true
		g.CurQuestion.CurDisputed.Correct = true
		for i, ans := range g.CurQuestion.Answers {
			if ans.Player.id() == g.CurQuestion.CurDisputed.Player.id() {
				adjustment := g.CurQuestion.Value
				if g.Penalty {
					adjustment = 2 * g.CurQuestion.Value
				}
				ans.Player.addToScore(adjustment)
				for j := i + 1; j < len(g.CurQuestion.Answers); j++ {
					adjAns := g.CurQuestion.Answers[j]
					adjustment = -g.CurQuestion.Value
					if !adjAns.Correct {
						adjustment *= -1
						if !g.Penalty {
							adjustment = 0
						}
					}
					adjAns.Player.addToScore(adjustment)
					if adjAns.Overturned {
						break
					}
				}
				break
			}
		}
		if err := g.jeopardyDB.AddAlternative(ctx, g.CurQuestion.CurDisputed.Answer, g.CurQuestion.Answer); err != nil {
			log.Errorf("Error adding alternative: %s", err.Error())
		}
		nextPicker = g.CurQuestion.CurDisputed.Player
	}
	g.Disputers = 0
	g.NonDisputers = 0
	g.setState(RecvPick, nextPicker)
	g.messageAllPlayers("Dispute resolved")
	return nil
}

func (g *Game) processWager(player GamePlayer, wager int) error {
	if !player.canWager() {
		return fmt.Errorf("player cannot wager")
	}
	player.cancelWagerTimeout()
	if min, max, ok := g.validWager(wager, player.score()); !ok {
		g.startWagerTimeout(player)
		_ = player.sendMessage(Response{
			Code:      socket.BadRequest,
			Message:   fmt.Sprintf("Invalid wager, must be between %d and %d", min, max),
			Game:      g,
			CurPlayer: player,
		})
		return nil
	}
	var msg string
	if g.Round == FinalRound {
		player.setFinalWager(wager)
		player.setCanWager(false)
		g.FinalWagers = append(g.FinalWagers, player.id())
		if len(g.FinalWagers) != g.NumFinalWagers {
			g.StartFinalWagerCountdown = false
			_ = player.sendMessage(Response{
				Code:      socket.Ok,
				Message:   "You wagered",
				Game:      g,
				CurPlayer: player,
			})
			return nil
		}
		g.setState(RecvAns, &Player{})
		msg = "All wagers received"
	} else {
		// daily double
		g.CurQuestion.Value = wager
		g.setState(RecvAns, player)
		msg = "Player wagered"
	}
	g.messageAllPlayers(msg)
	return nil
}

func (g *Game) processProtest(protestByPlayer GamePlayer, protestFor string) error {
	protestForPlayer, err := g.getPlayerById(protestFor)
	if err != nil {
		return err
	}
	if _, ok := protestForPlayer.finalProtestors()[protestByPlayer.id()]; ok {
		return nil
	}
	protestForPlayer.addFinalProtestor(protestByPlayer.id())
	if len(protestForPlayer.finalProtestors()) < g.acceptMajority() {
		_ = protestByPlayer.sendMessage(Response{
			Code:      socket.Ok,
			Message:   "You protested for " + protestForPlayer.name(),
			Game:      g,
			CurPlayer: protestByPlayer,
		})
		return nil
	}
	adjustment := protestForPlayer.finalWager()
	if protestForPlayer.finalCorrect() {
		adjustment *= -1
	}
	if g.Penalty {
		adjustment = 2 * adjustment
	}
	protestForPlayer.addToScore(adjustment)
	protestForPlayer.setFinalCorrect(!protestForPlayer.finalCorrect())
	g.setState(PostGame, &Player{})
	g.messageAllPlayers("Final Trivia result changed")
	return nil
}

func (g *Game) processFinalRoundAns(ctx context.Context, player GamePlayer, isCorrect bool, answer string) error {
	player.updateScore(g.CurQuestion.Value, isCorrect, g.Penalty, g.Round)
	g.FinalAnswers = append(g.FinalAnswers, player.id())
	player.setCanAnswer(false)
	player.setFinalAnswer(answer)
	player.setFinalCorrect(isCorrect)
	if g.roundEnded() {
		g.setState(PostGame, &Player{})
		g.saveGameAnalytics(ctx)
		g.messageAllPlayers("Final round ended")
		return nil
	}
	g.StartFinalAnswerCountdown = false
	_ = player.sendMessage(Response{
		Code:      socket.Ok,
		Message:   "You answered",
		Game:      g,
		CurPlayer: player,
	})
	return nil
}

func (g *Game) setState(state GameState, player GamePlayer) {
	switch state {
	case BoardIntro:
		for _, p := range g.Players {
			p.updateActions(p.id() == player.id(), false, false, false)
		}
		g.startBoardIntroTimeout()
	case RecvPick:
		if g.Round != FinalRound && g.roundEnded() {
			// Nothing left to pick. Hold here so players can read the last clue's
			// answer and dispute it, then move on to the next round.
			for _, p := range g.Players {
				p.updateActions(false, false, false, false)
			}
			g.startRoundReviewTimeout()
			break
		}
		g.RoundReviewTimeout = 0
		for _, p := range g.Players {
			p.updateActions(p.id() == player.id(), false, false, false)
		}
		g.startPickTimeout(player)
	case RecvBuzz:
		for _, p := range g.Players {
			p.updateActions(false, !inLists(p.id(), g.GuessedWrong, g.Passed), false, false)
		}
		g.startBuzzTimeout()
	case RecvAns:
		for _, p := range g.Players {
			canAnswer := p.id() == player.id()
			if g.Round == FinalRound {
				canAnswer = p.score() > 0 && !inLists(p.id(), g.FinalAnswers)
			}
			p.updateActions(false, false, canAnswer, false)
		}
		for _, p := range g.Players {
			if !p.canAnswer() {
				continue
			}
			g.startAnswerTimeout(p)
		}
	case RecvWager:
		for _, p := range g.Players {
			canWager := p.id() == player.id()
			if g.Round == FinalRound {
				canWager = p.score() > 0 && !inLists(p.id(), g.FinalWagers)
			}
			p.updateActions(false, false, false, canWager)
		}
		for _, p := range g.Players {
			if !p.canWager() {
				continue
			}
			g.startWagerTimeout(p)
		}
	case RecvDispute:
		for _, p := range g.Players {
			p.updateActions(false, false, false, false)
			p.setCanDispute(p.id() != player.id())
		}
		g.startDisputeTimeout()
	case PostGame:
		if g.Round == FinalRound {
			g.OfficialAnswer = g.FinalQuestion.Answer
		}
		for _, p := range g.Players {
			p.updateActions(false, false, false, false)
		}
	case PreGame:
		for _, p := range g.Players {
			p.updateActions(false, false, false, false)
		}
	}
	g.State = state
	if state == RecvPick {
		g.holdIfNobodyConnected()
	}
}

func (g *Game) messageAllPlayers(msg string, args ...any) {
	for _, p := range g.Players {
		_ = p.sendMessage(Response{
			Code:      socket.Ok,
			Message:   fmt.Sprintf(msg, args...),
			Game:      g,
			CurPlayer: p,
		})
	}
}

func (g *Game) startRound(player GamePlayer) {
	// Skip board intro if SKIP_BOARD_INTRO env var is set to "true"
	if os.Getenv("SKIP_BOARD_INTRO") == "true" {
		g.setState(RecvPick, player)
	} else {
		g.setState(BoardIntro, player)
	}
}

func (g *Game) startSecondRound() {
	g.Round = SecondRound
	g.resetGuesses()
	g.startRound(g.lowestPlayer())
}

func (g *Game) startFinalRound(ctx context.Context) {
	g.Round = FinalRound
	g.resetGuesses()
	g.CurQuestion = g.FinalQuestion
	// OfficialAnswer still holds the answer to the last board clue, which the client
	// shows in its feedback popup. The Final answer is only published at PostGame.
	g.NumFinalWagers = g.numFinalWagers()
	if g.NumFinalWagers < 2 {
		g.setState(PostGame, &Player{})
		g.saveGameAnalytics(ctx)
	} else {
		g.setState(RecvWager, &Player{})
	}
}

// Players can pause only while the game is being played, not while waiting
// to start, voting on a dispute, or after it ends.
// canPause allows pausing only on the board, between clues. Pausing during a
// clue would restart its timer on resume and give free thinking time.
func (g *Game) canPause() bool {
	return g.State == RecvPick && g.RoundReviewTimeout == 0
}

// pauseGame stops every timer. by is the player who paused, or nil for a disconnect.
// Pausing a game that is already paused keeps the original state and pause time.
func (g *Game) pauseGame(by GamePlayer) {
	if !g.Paused {
		g.PausedAt = time.Now()
		g.PausedState = g.State
		g.PausedBy, g.PausedByName = "", ""
		if by != nil {
			g.PausedBy, g.PausedByName = by.id(), by.name()
		}
	}
	g.Paused = true
	g.PauseLock = pauseLockSeconds
	g.Resuming = false
	g.cancelResumeTimeout()
	g.cancelBoardIntroTimeout()
	g.cancelPickTimeout()
	g.cancelBuzzTimeout()
	for _, p := range g.Players {
		p.pausePlayer()
	}
}

// requestResume starts the countdown back to play. Until the pause lock runs out,
// only the player who paused can do this.
func (g *Game) requestResume(player GamePlayer) {
	if g.Resuming || g.State == PreGame {
		// A disconnect pauses into PreGame, which resumes through StartGame
		return
	}
	locked := time.Since(g.PausedAt) < time.Duration(pauseLockSeconds)*time.Second
	if g.PausedBy != "" && player.id() != g.PausedBy && locked {
		return
	}
	g.Resuming = true
	g.ResumeCountdown = resumeCountdownSeconds
	g.startResumeTimeout()
	g.messageAllPlayers("%s is resuming the game", player.name())
}

func (g *Game) resumeGame() {
	g.cancelResumeTimeout()
	if g.Paused {
		g.State = g.PausedState
	}
	g.Paused = false
	g.Resuming = false
	g.PausedBy, g.PausedByName = "", ""
	state := g.State
	var player GamePlayer
	if state == PreGame || state == BoardIntro {
		state, player = RecvPick, g.Players[0]
	} else if state == RecvWager && g.Round != FinalRound {
		player = g.LastToPick
	} else if state == RecvPick {
		for _, p := range g.Players {
			if p.canPick() {
				player = p
			}
		}
	} else if state == RecvAns && g.Round != FinalRound {
		for _, p := range g.Players {
			if p.canAnswer() {
				player = p
			}
		}
	} else if state == RecvDispute {
		for _, p := range g.Players {
			if !p.canDispute() {
				player = p
			}
		}
	} else {
		player = &Player{}
	}
	if player == nil {
		player = &Player{}
	}
	g.setState(state, player)
}

// disconnectPlayer handles a closed game socket. The game keeps going: phones
// drop their connection whenever someone switches apps, and the page reconnects
// by itself. A game nobody comes back to is removed by CleanUpGames.
func (g *Game) disconnectPlayer(player GamePlayer, conn SafeConn) {
	if conn == nil || player.conn() != conn {
		// Already reconnected on a new socket, or already handled
		return
	}
	player.endConnections()
	g.messageAllPlayers("%s lost connection", player.name())
	g.holdIfNobodyConnected()
}

func (g *Game) humansConnected() bool {
	for _, p := range g.Players {
		if !p.isBot() && p.conn() != nil {
			return true
		}
	}
	return false
}

// holdIfNobodyConnected pauses the game on the board when every person has lost
// connection, so bots don't play on without them. It only pauses on the board
// (see canPause); a clue in progress finishes first, and setState calls this again
// when the board comes back.
func (g *Game) holdIfNobodyConnected() {
	if g.Paused || !g.canPause() || g.humansConnected() {
		return
	}
	g.pauseGame(nil)
	g.messageAllPlayers("Game paused until a player comes back")
}

func (g *Game) nextQuestion(ctx context.Context, player GamePlayer, isCorrect bool) {
	player.updateScore(g.CurQuestion.Value, isCorrect, g.Penalty, g.Round)
	if !isCorrect {
		g.GuessedWrong = append(g.GuessedWrong, player.id())
	}
	if isCorrect || g.CurQuestion.DailyDouble || g.noPlayerCanBuzz() {
		g.disableQuestion()
	}
	var msg string
	if g.roundEnded() {
		g.resetGuesses()
		g.setState(RecvPick, player)
		msg = "Round ended"
	} else if g.noPlayerCanBuzz() {
		g.resetGuesses()
		g.setState(RecvPick, g.LastToPick)
		msg = "All players guessed wrong"
	} else if isCorrect || g.CurQuestion.DailyDouble {
		g.resetGuesses()
		g.setState(RecvPick, player)
		msg = "Question is complete"
	} else {
		g.Disputers = 0
		g.NonDisputers = 0
		g.setState(RecvBuzz, &Player{})
		msg = "Player answered incorrectly"
	}
	g.messageAllPlayers(msg)
}

func (g *Game) skipQuestion(ctx context.Context) {
	var msg string
	g.disableQuestion()
	if g.roundEnded() {
		g.resetGuesses()
		g.setState(RecvPick, g.LastToPick)
		msg = "Round ended"
	} else {
		g.resetGuesses()
		g.setState(RecvPick, g.LastToPick)
		msg = "Question unanswered"
	}
	g.messageAllPlayers(msg)
}

func (g *Game) initDispute(player GamePlayer) error {
	ans, canDispute := g.getIncorrectAns(player)
	if !canDispute {
		return fmt.Errorf("player cannot initiate dispute")
	}
	g.cancelPickTimeout()
	for _, p := range g.Players {
		if p.canPick() {
			g.DisputePicker = p
		}
	}
	g.Disputers = 1
	ans.HasDisputed = true
	g.CurQuestion.CurDisputed = ans
	g.setState(RecvDispute, player)
	g.messageAllPlayers("Player %s disputed the answer", player.name())
	return nil
}

func (g *Game) getIncorrectAns(player GamePlayer) (*Answer, bool) {
	for _, ans := range g.CurQuestion.Answers {
		if ans.Player.id() == player.id() && !ans.HasDisputed && !ans.Correct && ans.Answer != "answer-timeout" {
			return ans, true
		} else if ans.Overturned {
			return &Answer{}, false
		}
	}
	return &Answer{}, false
}

func (g *Game) roundEnded() bool {
	if g.Round == FinalRound {
		return len(g.FinalAnswers) == g.NumFinalWagers
	}
	curRound := g.FirstRound
	if g.Round == SecondRound {
		curRound = g.SecondRound
	}
	for _, category := range curRound {
		for _, question := range category.Questions {
			if question.CanChoose {
				return false
			}
		}
	}
	return true
}

func (g *Game) handleRoundEnd(ctx context.Context) {
	g.RoundReviewTimeout = 0
	if g.Round == FirstRound {
		g.FirstRoundScore = g.getAvgScore()
	} else if g.Round == SecondRound {
		g.SecondRoundScore = g.getAvgScore()
	}
	if g.Round == FirstRound && g.FullGame {
		g.startSecondRound()
	} else {
		g.startFinalRound(ctx)
	}
}

func (g *Game) resetGuesses() {
	g.GuessedWrong = []string{}
	g.Passed = []string{}
	g.Disputers = 0
	g.NonDisputers = 0
}

func (g *Game) getPlayerById(id string) (GamePlayer, error) {
	for _, p := range g.Players {
		if p.id() == id {
			return p, nil
		}
	}
	return &Player{}, fmt.Errorf("Player not found in game %s", g.Name)
}

func (g *Game) getAvgScore() float64 {
	total := 0.0
	players := 0
	for _, p := range g.Players {
		if !p.isBot() {
			total += float64(p.score())
			players++
		}
	}
	return total / float64(players)
}

func (g *Game) noPlayerCanBuzz() bool {
	return len(g.Passed)+len(g.GuessedWrong) == len(g.Players)
}

func (g *Game) lowestPlayer() GamePlayer {
	lowest := g.Players[0]
	for _, p := range g.Players {
		if p.score() < lowest.score() {
			lowest = p
		}
	}
	return lowest
}

func (g *Game) numFinalWagers() int {
	numWagers := 0
	for _, p := range g.Players {
		if p.score() > 0 {
			numWagers++
		}
	}
	return numWagers
}

func (g *Game) roundMax() int {
	switch g.Round {
	case FirstRound:
		return 1000
	case SecondRound:
		return 2000
	}
	return 0
}

func (g *Game) validWager(wager, score int) (int, int, bool) {
	minWager := 5
	if g.Round == FinalRound {
		minWager = 0
	}
	return minWager, max(score, g.roundMax()), wager >= minWager && wager <= max(score, g.roundMax())
}

func (g *Game) numBots() int {
	bots := 0
	for _, p := range g.Players {
		if p.isBot() {
			bots++
		}
	}
	return bots
}

func (g *Game) numPlayers() int {
	players := 0
	for _, p := range g.Players {
		if p.conn() != nil {
			players++
		}
	}
	return players
}

func (g *Game) numHumans() int {
	return g.numPlayers() - g.numBots()
}

func (g *Game) acceptMajority() int {
	return (g.numPlayers() / 2) + 1
}

func (g *Game) declineMajority() int {
	return (g.numPlayers() + 1) / 2
}

func (g *Game) nextImg() string {
	return playerImgs[(len(g.Players)-g.numBots()+g.imgOffset)%len(playerImgs)]
}

func inLists(playerId string, lists ...[]string) bool {
	for _, list := range lists {
		for _, id := range list {
			if id == playerId {
				return true
			}
		}
	}
	return false
}
