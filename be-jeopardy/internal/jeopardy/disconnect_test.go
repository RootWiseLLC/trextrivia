package jeopardy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeConn is a socket that accepts writes and blocks reads until closed
type fakeConn struct{ closed chan struct{} }

func newFakeConn() *fakeConn { return &fakeConn{closed: make(chan struct{})} }

func (c *fakeConn) ReadMessage() (int, []byte, error) {
	<-c.closed
	return 0, nil, assert.AnError
}
func (c *fakeConn) WriteJSON(interface{}) error { return nil }
func (c *fakeConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}

// newConnectedGame is a two-person game on the board with both players connected
func newConnectedGame(t *testing.T) (*Game, *Player, *Player) {
	t.Helper()
	g, p1, p2 := newPauseTestGame(t)
	require.NotNil(t, p1.conn())
	require.False(t, g.Paused)
	return g, p1, p2
}

func TestDisconnect(t *testing.T) {
	t.Run("one player dropping doesn't pause the others", func(t *testing.T) {
		g, p1, _ := newConnectedGame(t)

		g.disconnectPlayer(p1, p1.conn())

		assert.Nil(t, p1.conn())
		assert.False(t, g.Paused)
		assert.Equal(t, RecvPick, g.State)
	})

	t.Run("the game holds on the board when nobody is connected", func(t *testing.T) {
		g, p1, p2 := newConnectedGame(t)

		g.disconnectPlayer(p1, p1.conn())
		g.disconnectPlayer(p2, p2.conn())

		assert.True(t, g.Paused)
		assert.Empty(t, g.PausedBy, "nobody owns this pause")
		assert.Equal(t, RecvPick, g.PausedState)
	})

	t.Run("bots don't count as connected", func(t *testing.T) {
		g, p1, _ := newConnectedGame(t)
		// A bot that drops every message, so it never acts; only its isBot matters here
		bot := NewBot("bot", 0)
		bot.done = make(chan struct{})
		close(bot.done)
		g.Players = []GamePlayer{p1, bot}

		g.disconnectPlayer(p1, p1.conn())

		assert.True(t, g.Paused)
	})

	t.Run("a clue in progress finishes, then the game holds on the board", func(t *testing.T) {
		g, p1, p2 := newConnectedGame(t)
		g.State = RecvBuzz

		g.disconnectPlayer(p1, p1.conn())
		g.disconnectPlayer(p2, p2.conn())
		assert.False(t, g.Paused, "no pause during a clue")

		g.setState(RecvPick, p1)
		assert.True(t, g.Paused)
	})

	t.Run("the close of a replaced socket is ignored", func(t *testing.T) {
		g, p1, _ := newConnectedGame(t)
		old := p1.conn()
		fresh := newFakeConn()
		p1.setConn(fresh) // reconnected before the old socket's close arrived

		g.disconnectPlayer(p1, old)

		assert.Same(t, fresh, p1.conn())
		assert.False(t, g.Paused)
	})

	t.Run("whoever comes back can resume a hold", func(t *testing.T) {
		g, p1, p2 := newConnectedGame(t)
		g.disconnectPlayer(p1, p1.conn())
		g.disconnectPlayer(p2, p2.conn())
		require.True(t, g.Paused)

		p2.setConn(newFakeConn())
		require.NoError(t, g.processMsg(context.Background(), pauseMsg(p2, RecvPick, -1)))

		assert.True(t, g.Resuming)
	})
}
