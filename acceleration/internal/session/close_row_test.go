package session

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// CloseRowSuite is what CloseRow leaves alone before it reads anything: a session this router is
// opening or closing. Its store is closed, so a CloseRow that got as far as reading the row fails.
type CloseRowSuite struct {
	suite.Suite
}

func TestCloseRowSuite(t *testing.T) {
	suite.Run(t, new(CloseRowSuite))
}

func (s *CloseRowSuite) manager() *Manager {
	closed, err := store.Open("postgres://nobody@127.0.0.1:1/none?sslmode=disable")
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())
	return &Manager{
		options: ManagerOptions{Store: closed}, logger: slog.New(slog.DiscardHandler),
		sessions: map[Key]*Session{}, opening: map[Key]struct{}{}, closingKeys: map[Key]int{},
	}
}

var backendOwner = Owner{CustomerID: "app-1", Kind: auth.KindServer}

func (s *CloseRowSuite) TestASessionBeingOpenedHereIsLeftAlone() {
	m := s.manager()
	m.opening[Key{"app-1", "one"}] = struct{}{}

	ended, err := m.CloseRow(s.T().Context(), "one", backendOwner)

	s.NoError(err)
	s.False(ended)
	delete(m.opening, Key{"app-1", "one"})
	_, err = m.CloseRow(s.T().Context(), "one", backendOwner)
	s.Error(err, "once it is open the row is read")
}

func (s *CloseRowSuite) TestASessionClosingHereIsLeftAlone() {
	m := s.manager()
	closing := &Session{id: "one", spec: Spec{CustomerID: "app-1"}}
	m.sessions[closing.Key()] = closing
	done, held := m.take(closing)
	s.Require().True(held)

	ended, err := m.CloseRow(s.T().Context(), "one", backendOwner)

	s.NoError(err)
	s.False(ended, "its own close is still to write how it ended")
	done()
	_, err = m.CloseRow(s.T().Context(), "one", backendOwner)
	s.Error(err, "once it has closed the row is read")
	s.Empty(m.closingKeys)
}

func (s *CloseRowSuite) TestASessionHeldHereIsLeftAloneWhoeverAsks() {
	m := s.manager()
	held := &Session{id: "one", spec: Spec{CustomerID: "app-1", CallerKind: auth.KindServer}}
	m.sessions[held.Key()] = held

	ended, err := m.CloseRow(s.T().Context(), "one", Owner{CustomerID: "app-1", UserID: "bob", Kind: auth.KindAuthenticated})

	s.NoError(err)
	s.False(ended, "a user who is not shown the session still does not end its row")
}
