package jeopardy

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newPauseTestGame returns a game with two players, waiting on p1 to pick.
func newPauseTestGame(t *testing.T) (*Game, *Player, *Player) {
	t.Helper()
	g, p1, p2 := newReviewTestGame(t)
	for _, c := range g.FirstRound {
		for _, q := range c.Questions {
			q.CanChoose = true
		}
	}
	g.setState(RecvPick, p1)
	t.Cleanup(func() { g.cancelResumeTimeout() })
	return g, p1, p2
}

func pauseMsg(p GamePlayer, state GameState, pause int) Message {
	return Message{Player: p, State: state, Pause: pause}
}

func TestPause(t *testing.T) {
	ctx := context.Background()

	t.Run("pausing records who paused and keeps the state", func(t *testing.T) {
		g, p1, _ := newPauseTestGame(t)

		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, 1)))

		assert.True(t, g.Paused)
		assert.Equal(t, p1.id(), g.PausedBy)
		assert.Equal(t, "p1", g.PausedByName)
		assert.Equal(t, RecvPick, g.PausedState)
		assert.Equal(t, pauseLockSeconds, g.PauseLock)
		assert.False(t, g.Resuming)
	})

	t.Run("only the pauser can resume before the lock runs out", func(t *testing.T) {
		g, p1, p2 := newPauseTestGame(t)
		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, 1)))

		require.NoError(t, g.processMsg(ctx, pauseMsg(p2, RecvPick, -1)))
		assert.False(t, g.Resuming, "p2 is locked out")

		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, -1)))
		assert.True(t, g.Resuming)
		assert.True(t, g.Paused, "still paused during the countdown")
		assert.Equal(t, resumeCountdownSeconds, g.ResumeCountdown)
	})

	t.Run("anyone can resume after the lock runs out", func(t *testing.T) {
		g, p1, p2 := newPauseTestGame(t)
		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, 1)))
		g.PausedAt = time.Now().Add(-time.Duration(pauseLockSeconds+1) * time.Second)

		require.NoError(t, g.processMsg(ctx, pauseMsg(p2, RecvPick, -1)))
		assert.True(t, g.Resuming)
	})

	t.Run("play restarts after the countdown", func(t *testing.T) {
		g, p1, _ := newPauseTestGame(t)
		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, 1)))
		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, -1)))

		assert.Eventually(t, func() bool { return !g.Paused }, time.Duration(resumeCountdownSeconds+2)*time.Second, 50*time.Millisecond)
		assert.Equal(t, RecvPick, g.State)
		assert.False(t, g.Resuming)
		assert.Empty(t, g.PausedBy)
	})

	t.Run("pausing again during the countdown cancels it", func(t *testing.T) {
		g, p1, _ := newPauseTestGame(t)
		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, 1)))
		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, -1)))

		g.pauseGame(nil)

		assert.False(t, g.Resuming)
		time.Sleep(time.Duration(resumeCountdownSeconds)*time.Second + 300*time.Millisecond)
		assert.True(t, g.Paused, "the cancelled countdown must not resume the game")
		assert.Equal(t, RecvPick, g.PausedState, "pausing again keeps the original state")
		assert.Equal(t, p1.id(), g.PausedBy)
	})

	t.Run("can only pause on the board, not during a clue", func(t *testing.T) {
		g, p1, _ := newPauseTestGame(t)
		for _, state := range []GameState{PreGame, BoardIntro, RecvBuzz, RecvAns, RecvWager, RecvDispute, PostGame} {
			g.State = state
			require.NoError(t, g.processMsg(ctx, pauseMsg(p1, state, 1)))
			assert.False(t, g.Paused, "state %d", state)
		}
	})

	t.Run("cannot pause during the end-of-round review", func(t *testing.T) {
		g, p1, _ := newPauseTestGame(t)
		g.RoundReviewTimeout = 10
		require.NoError(t, g.processMsg(ctx, pauseMsg(p1, RecvPick, 1)))
		assert.False(t, g.Paused)
	})
}
