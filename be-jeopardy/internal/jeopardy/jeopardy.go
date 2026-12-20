package jeopardy

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/db"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/log"
	"github.com/rileythomp/jeopardy/be-jeopardy/internal/socket"
)

type GameRequest struct {
	PlayerName            string        `json:"name"`
	PlayerImg             string        `json:"imgUrl"`
	PlayerEmail           string        `json:"email"`
	Bots                  int           `json:"bots"`
	FullGame              bool          `json:"fullGame"`
	Penalty               bool          `json:"penalty"`
	PickConfig            int           `json:"pickConfig"`
	BuzzConfig            int           `json:"buzzConfig"`
	AnswerConfig          int           `json:"answerConfig"`
	WagerConfig           int           `json:"wagerConfig"`
	FirstRoundCategories  []db.Category `json:"firstRoundCategories"`
	SecondRoundCategories []db.Category `json:"secondRoundCategories"`
}

var GameFull = fmt.Errorf("Game is full")

// HTTP handlers, game goroutines and the cleanup ticker all use these maps.
// Go crashes the whole server on concurrent map writes, so every access holds gamesMu.
var (
	gamesMu      sync.Mutex
	privateGames = map[string]*Game{}
	publicGames  = map[string]*Game{}
	playerGames  = map[string]*Game{}
)

// Games are removed after this long with no moves, chat, reactions or joins
const idleGameTimeout = 2 * time.Hour

// Paused games are removed sooner, since nobody is waiting on them
const pausedGameTimeout = time.Hour

func validatePlayerName(name string) error {
	if len(name) < 1 || len(name) > 50 {
		return fmt.Errorf("Invalid player name")
	}
	return nil
}

func (g *Game) validateName(name string) error {
	if err := validatePlayerName(name); err != nil {
		return err
	}
	for _, p := range g.Players {
		if p.name() == name && p.conn() != nil {
			return fmt.Errorf("Sorry, %s is already taken", name)
		}
	}
	return nil
}

func CreatePrivateGame(ctx context.Context, req GameRequest) (*Game, string, error, int) {
	config, err := NewConfig(
		req.FullGame, req.Penalty, req.Bots,
		req.PickConfig, req.BuzzConfig, req.AnswerConfig, req.WagerConfig,
		req.FirstRoundCategories, req.SecondRoundCategories,
	)
	if err != nil {
		return &Game{}, "", err, socket.BadRequest
	}
	if err := validatePlayerName(req.PlayerName); err != nil {
		return &Game{}, "", err, socket.BadRequest
	}
	game, err := NewGame(ctx, gameDB, config)
	if err != nil {
		return &Game{}, "", err, socket.ServerError
	}

	imgUrl := req.PlayerImg
	if imgUrl == "" {
		imgUrl = game.nextImg()
	}
	player := NewPlayer(req.PlayerName, imgUrl, req.PlayerEmail)
	game.Players = append(game.Players, player)

	for i := 0; i < game.Bots; i++ {
		bot := NewBot(genBotName(), i)
		game.Players = append(game.Players, bot)
		bot.processMessages(game.done)
	}

	gamesMu.Lock()
	privateGames[game.Name] = game
	playerGames[player.Id] = game
	gamesMu.Unlock()

	return game, player.Id, nil, 0
}

func JoinPublicGame(ctx context.Context, req GameRequest) (*Game, string, error, int) {
	var game *Game
	gamesMu.Lock()
	for _, g := range publicGames {
		if len(g.Players) < maxPlayers && g.validateName(req.PlayerName) == nil {
			game = g
			break
		}
	}
	gamesMu.Unlock()
	if game == nil {
		config, err := NewConfig(
			req.FullGame, req.Penalty, req.Bots,
			req.PickConfig, req.BuzzConfig, req.AnswerConfig, req.WagerConfig,
			req.FirstRoundCategories, req.SecondRoundCategories,
		)
		if err != nil {
			return &Game{}, "", err, socket.BadRequest
		}
		game, err = NewGame(ctx, gameDB, config)
		if err != nil {
			return &Game{}, "", err, socket.ServerError
		}
		gamesMu.Lock()
		publicGames[game.Name] = game
		gamesMu.Unlock()
	}

	if err := game.validateName(req.PlayerName); err != nil {
		return &Game{}, "", err, socket.BadRequest
	}
	imgUrl := req.PlayerImg
	if imgUrl == "" {
		imgUrl = game.nextImg()
	}
	player := NewPlayer(req.PlayerName, imgUrl, req.PlayerEmail)
	game.Players = append(game.Players, player)
	game.touch()
	gamesMu.Lock()
	playerGames[player.Id] = game
	gamesMu.Unlock()

	return game, player.Id, nil, socket.Ok
}

func findGame(joinCode string) *Game {
	gamesMu.Lock()
	defer gamesMu.Unlock()
	for _, g := range publicGames {
		if strings.EqualFold(g.Name, joinCode) || strings.EqualFold(g.Code, joinCode) {
			return g
		}
	}
	for _, g := range privateGames {
		if strings.EqualFold(g.Name, joinCode) || strings.EqualFold(g.Code, joinCode) {
			return g
		}
	}
	return nil
}

func JoinGameByCode(req GameRequest, joinCode string) (*Game, string, error) {
	game := findGame(joinCode)
	if game == nil {
		return &Game{}, "", fmt.Errorf("Game not found")
	}

	if err := game.validateName(req.PlayerName); err != nil {
		return &Game{}, "", err
	}

	var player GamePlayer
	for _, p := range game.Players {
		if p.conn() == nil {
			gamesMu.Lock()
			delete(playerGames, p.id())
			gamesMu.Unlock()
			player = p
			player.setId(uuid.New().String())
			player.setName(req.PlayerName)
			imgUrl := req.PlayerImg
			if imgUrl == "" {
				imgUrl = game.nextImg()
			}
			player.setImg(imgUrl)
			break
		}
	}
	if player == nil {
		if len(game.Players) >= maxPlayers {
			return &Game{}, "", GameFull
		}
		imgUrl := req.PlayerImg
		if imgUrl == "" {
			imgUrl = game.nextImg()
		}
		player = NewPlayer(req.PlayerName, imgUrl, req.PlayerEmail)
		game.Players = append(game.Players, player)
	}

	game.touch()
	gamesMu.Lock()
	playerGames[player.id()] = game
	gamesMu.Unlock()

	return game, player.id(), nil
}

func GetPlayerGame(playerId string) (*Game, error) {
	gamesMu.Lock()
	game, ok := playerGames[playerId]
	gamesMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("No game found for player")
	}
	return game, nil
}

func AddBot(playerId string) error {
	game, err := GetPlayerGame(playerId)
	if err != nil {
		return err
	}

	var bot *Bot
	for i, p := range game.Players {
		if p.conn() == nil {
			gamesMu.Lock()
			delete(playerGames, p.id())
			gamesMu.Unlock()
			bot = NewBot(genBotName(), game.numBots())
			bot.copyState(p)
			game.Players[i] = bot
			break
		}
	}
	if bot == nil {
		if len(game.Players) >= maxPlayers {
			return GameFull
		}
		bot = NewBot(genBotName(), game.numBots())
		game.Players = append(game.Players, bot)
	}

	bot.processMessages(game.done)
	game.touch()

	game.messageAllPlayers("Waiting to start")

	return nil
}

func PlayGame(playerId, gameName string, conn SafeConn) error {
	game, err := GetPlayerGame(playerId)
	if err != nil {
		return err
	}

	if game.Name != gameName {
		log.Errorf("Player's current game name '%s' and given game name '%s' do not match", game.Name, gameName)
		return fmt.Errorf("Game names do not match")
	}

	player, err := game.getPlayerById(playerId)
	if err != nil {
		return err
	}
	// A phone that switched apps often leaves its old socket looking open, so a
	// reconnect replaces it instead of being refused
	if old := player.conn(); old != nil {
		_ = old.Close()
	}
	player.setConn(conn)
	game.touch()
	player.sendPings()
	player.readMessages(game)

	if game.State == PreGame {
		game.messageAllPlayers("Waiting to start")
	} else {
		game.messageAllPlayers("%s is connected", player.name())
	}

	// The game was held because everyone lost connection: carry on, with the
	// usual 3-2-1, now that someone is back. A pause a player chose stays put.
	if game.Paused && game.PausedBy == "" && !player.isBot() {
		game.sendMsg(Message{Player: player, State: game.State, Pause: -1})
	}

	return nil
}

func StartGame(playerId string) error {
	game, err := GetPlayerGame(playerId)
	if err != nil {
		return err
	}

	game.touch()
	if game.Paused {
		game.resumeGame()
	} else {
		if game.State == PreGame {
			game.markCategoriesUsed()
		}
		game.startRound(game.Players[0])
	}
	game.messageAllPlayers("We are ready to play")

	return nil
}

func LeaveGame(playerId string) error {
	game, err := GetPlayerGame(playerId)
	if err != nil {
		return err
	}

	player, err := game.getPlayerById(playerId)
	if err != nil {
		return err
	}

	game.sendDisconnect(player, player.conn())

	return nil
}

var searchDB *db.JeopardyDB
var analyticsDB *db.JeopardyDB

// One pool shared by every game. Each game used to open its own pool, which
// held Postgres connections for up to 30 minutes after it finished.
var gameDB *db.JeopardyDB

const gameDBMaxConns = 10
var supabase *db.SupabaseDB

// RefreshCategoryRotation rebuilds the list of categories boards pick from.
// Call it once at server start, after clues are loaded or changed.
func RefreshCategoryRotation() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return gameDB.RefreshCategoryRotation(ctx)
}

func init() {
	ctx := context.Background()
	var err error
	searchDB, err = db.NewJeopardyDB(ctx)
	if err != nil {
		log.Fatalf("Error connecting to database: %s", err.Error())
	}
	analyticsDB, err = db.NewJeopardyDB(ctx)
	if err != nil {
		log.Fatalf("Error connecting to database: %s", err.Error())
	}
	gameDB, err = db.NewJeopardyDBWithMaxConns(ctx, gameDBMaxConns)
	if err != nil {
		log.Fatalf("Error connecting to database: %s", err.Error())
	}
	supabase, err = db.NewSupabaseDB(ctx)
	if err != nil {
		log.Fatalf("Error connecting to database: %s", err.Error())
	}
}

func SearchCategories(ctx context.Context, category, rounds string) ([]db.Category, error) {
	if category == "" {
		return []db.Category{}, nil
	}
	start := ""
	if len(category) > 2 {
		start = "%"
	}
	secondRound := 2
	if rounds == "first" {
		secondRound = 1
	}
	categories, err := searchDB.SearchCategories(ctx, strings.ToLower(category), start, secondRound)
	if err != nil {
		log.Errorf("Error searching categories: %s", err.Error())
		return nil, err
	}
	return categories, nil
}

// CleanUpGames removes games nobody has touched in a while, including ones
// that never started or finished with players' tabs still open.
func CleanUpGames() {
	gamesMu.Lock()
	var stale []*Game
	for _, games := range []map[string]*Game{publicGames, privateGames} {
		for _, game := range games {
			if game.isStale(time.Now()) {
				stale = append(stale, game)
			}
		}
	}
	total := len(publicGames) + len(privateGames)
	gamesMu.Unlock()

	for _, game := range stale {
		log.Infof("Removing game %s, idle since %s", game.Name, game.lastActive().Format(time.RFC3339))
		removeGame(game)
	}
	log.Infof("Game cleanup: removed %d of %d games", len(stale), total)
}

func (g *Game) isStale(now time.Time) bool {
	if now.Sub(g.lastActive()) > idleGameTimeout {
		return true
	}
	return g.Paused && now.Sub(g.PausedAt) > pausedGameTimeout
}

// removeGame takes the game out of the lists and tells its goroutines to stop.
// Callers must not hold gamesMu.
func removeGame(g *Game) {
	gamesMu.Lock()
	delete(publicGames, g.Name)
	delete(privateGames, g.Name)
	for id, game := range playerGames {
		if game == g {
			delete(playerGames, id)
		}
	}
	gamesMu.Unlock()
	g.stop()
}
