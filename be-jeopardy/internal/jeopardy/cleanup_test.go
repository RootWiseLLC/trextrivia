package jeopardy

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func registerTestGame(t *testing.T) (*Game, *Player) {
	t.Helper()
	g, p1, p2 := newReviewTestGame(t)
	gamesMu.Lock()
	privateGames[g.Name] = g
	playerGames[p1.id()] = g
	playerGames[p2.id()] = g
	gamesMu.Unlock()
	t.Cleanup(func() { removeGame(g) })
	return g, p1
}

func TestIsStale(t *testing.T) {
	g, _, _ := newReviewTestGame(t)
	now := time.Now()

	assert.False(t, g.isStale(now), "just created")

	g.lastActivity.Store(now.Add(-idleGameTimeout - time.Minute).UnixNano())
	assert.True(t, g.isStale(now), "idle too long")

	g.touch()
	g.Paused = true
	g.PausedAt = now.Add(-pausedGameTimeout - time.Minute)
	assert.True(t, g.isStale(now), "paused too long, even with recent activity")

	g.PausedAt = now
	assert.False(t, g.isStale(now))
}

func TestCleanUpRemovesOnlyStaleGames(t *testing.T) {
	stale, staleP := registerTestGame(t)
	fresh, freshP := registerTestGame(t)
	stale.lastActivity.Store(time.Now().Add(-idleGameTimeout - time.Minute).UnixNano())

	CleanUpGames()

	_, err := GetPlayerGame(staleP.id())
	assert.Error(t, err, "stale game's players are unlinked")
	assert.True(t, stale.stopped())

	g, err := GetPlayerGame(freshP.id())
	require.NoError(t, err)
	assert.Same(t, fresh, g)
	assert.False(t, fresh.stopped())
}

func TestRemovedGameReleasesSenders(t *testing.T) {
	g, p1 := registerTestGame(t)
	removeGame(g)
	removeGame(g) // a second removal is harmless

	// None of these may block now that nothing reads the game's channels
	finished := make(chan struct{})
	go func() {
		g.sendMsg(Message{Player: p1})
		g.sendDisconnect(p1, nil)
		g.sendChat(ChatMessage{})
		g.sendReaction(Reaction{})
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("a send into a removed game blocked")
	}
}

func TestRemovedGameStopsBots(t *testing.T) {
	g, _ := registerTestGame(t)
	bot := NewBot("bot", 0)
	bot.processMessages(g.done)

	removeGame(g)

	sent := make(chan struct{})
	go func() {
		_ = bot.sendMessage(Response{Game: g})
		close(sent)
	}()
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("sending to a removed game's bot blocked")
	}
}

func TestRemovingGamesFreesGoroutines(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 50; i++ {
		g, _ := registerTestGame(t)
		removeGame(g)
	}
	// Each game starts 3 loops; give them a moment to see done and exit
	assert.Eventually(t, func() bool {
		return runtime.NumGoroutine() <= before+5
	}, 3*time.Second, 50*time.Millisecond, "goroutines left behind by removed games")
}

// Before the lock, this crashed the process with "concurrent map writes"
func TestGameMapsAreSafeConcurrently(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			g := &Game{Name: fmt.Sprintf("race-%d", i), GameChannels: GameChannels{
				done: make(chan struct{}), stopOnce: &sync.Once{}, lastActivity: &atomic.Int64{},
			}}
			gamesMu.Lock()
			privateGames[g.Name] = g
			playerGames[g.Name] = g
			gamesMu.Unlock()
			_ = findGame(g.Name)
			_, _ = GetPlayerGame(g.Name)
			removeGame(g)
		}(i)
	}
	CleanUpGames()
	wg.Wait()
}
