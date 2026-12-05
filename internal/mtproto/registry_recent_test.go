package mtproto

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/transport"
)

func TestRecentIDs(t *testing.T) {
	r := newRecentIDs()
	require.True(t, r.add(1))
	require.False(t, r.add(1))

	for i := range int64(recentIDsSize) {
		require.True(t, r.add(100+i))
	}

	require.True(t, r.add(1), "forgotten after recentIDsSize newer ids")
	require.False(t, r.add(100+recentIDsSize-1))
}

type fakeConn struct {
	transport.Conn

	id int
}

// A request sent again on a new connection of the same session, while the
// old one still runs it, is the same request.
func TestFirstSeenAcrossTransports(t *testing.T) {
	r := newRegistry(NewInMemoryKeys())
	a, b := &fakeConn{id: 1}, &fakeConn{id: 2}

	require.True(t, r.firstSeen(7, 100), "unknown session")
	r.createConnection(7, a)
	require.True(t, r.firstSeen(7, 100))
	require.False(t, r.firstSeen(7, 100))

	r.createConnection(7, b)
	require.False(t, r.firstSeen(7, 100))
	require.True(t, r.firstSeen(7, 101))
	require.True(t, r.firstSeen(8, 100), "other sessions are apart")
}
