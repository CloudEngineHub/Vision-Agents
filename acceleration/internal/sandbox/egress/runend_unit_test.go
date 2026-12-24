package egress

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/suite"
)

// EndGateSuite runs endGate on bodies that end in each way a reader may end: with their last bytes, or with a read of
// no bytes after them.
type EndGateSuite struct {
	suite.Suite
}

func TestEndGateSuite(t *testing.T) {
	suite.Run(t, new(EndGateSuite))
}

// gate is an endGate over body, declared as length bytes (-1 for none), whose check returns failed and counts its calls.
func gate(body string, length int64, failed error, checks *int) *endGate {
	return &endGate{ReadCloser: io.NopCloser(strings.NewReader(body)), left: length,
		check: func() error { *checks++; return failed }}
}

// TestALastReadWithoutEOFIsHeldBack: a body with a declared length can end with a read that holds its last bytes and
// no EOF (strings.Reader does), and the transport reads no more than the length (io.LimitReader). The gate fails that
// read, so the last bytes never go on.
func (s *EndGateSuite) TestALastReadWithoutEOFIsHeldBack() {
	checks := 0
	body := gate("0123456789", 10, errEndedFirst, &checks)

	got, err := io.ReadAll(io.LimitReader(body, 10))

	s.ErrorIs(err, errEndedFirst)
	s.Empty(got)
	s.Equal(1, checks)
}

// TestTheBytesBeforeTheEndGoOn: the gate fails only the read that ends the body.
func (s *EndGateSuite) TestTheBytesBeforeTheEndGoOn() {
	checks := 0
	body := gate("0123456789", 10, errEndedFirst, &checks)
	first := make([]byte, 4)

	n, err := body.Read(first)

	s.Require().NoError(err)
	s.Equal("0123", string(first[:n]))
	s.Equal(0, checks)
}

// TestAChunkedBodyIsCheckedAtItsEOF: a body with no declared length ends at EOF, which the gate replaces with the
// check's error, so the transport writes no last chunk.
func (s *EndGateSuite) TestAChunkedBodyIsCheckedAtItsEOF() {
	checks := 0
	body := gate("0123456789", -1, errEndedFirst, &checks)

	got, err := io.ReadAll(body)

	s.ErrorIs(err, errEndedFirst)
	s.Equal("0123456789", string(got))
	s.Equal(1, checks)
}

// TestABodyWhoseCheckPassesGoesOnWhole: a body whose grants still hold at its end is read whole, and checked once,
// however often it is read after its end.
func (s *EndGateSuite) TestABodyWhoseCheckPassesGoesOnWhole() {
	for _, length := range []int64{10, -1} {
		checks := 0
		body := gate("0123456789", length, nil, &checks)

		got, err := io.ReadAll(body)
		_, again := body.Read(make([]byte, 1))

		s.Require().NoError(err, length)
		s.Equal("0123456789", string(got), length)
		s.ErrorIs(again, io.EOF, length)
		s.Equal(1, checks, length)
	}
}

// TestAReadOfNoBytesChecksNothing: the server's own 100 Continue comes from a read of no bytes (inner), which is no end.
func (s *EndGateSuite) TestAReadOfNoBytesChecksNothing() {
	checks := 0
	body := gate("0123456789", 10, errEndedFirst, &checks)

	_, err := body.Read(nil)

	s.Require().NoError(err)
	s.Equal(0, checks)
}

// TestAFailedGateKeepsFailing: once the check failed, every read fails with its error.
func (s *EndGateSuite) TestAFailedGateKeepsFailing() {
	checks := 0
	unread := storeError{err: errors.New("redis: closed")}
	body := gate("0123456789", -1, unread, &checks)

	_, _ = io.ReadAll(body)
	_, err := body.Read(make([]byte, 1))

	s.ErrorAs(err, &storeError{})
	s.Equal(1, checks)
}

// TestALastReadThatBringsEOFIsHeldBack: a reader can return a body's last bytes together with EOF (net/http's body of a
// declared length does). The gate fails that read, with or without a declared length, so none of its bytes go on.
func (s *EndGateSuite) TestALastReadThatBringsEOFIsHeldBack() {
	for _, length := range []int64{10, -1} {
		checks := 0
		body := &endGate{ReadCloser: io.NopCloser(iotest.DataErrReader(strings.NewReader("0123456789"))), left: length,
			check: func() error { checks++; return errEndedFirst }}

		got, err := io.ReadAll(io.LimitReader(body, 10))

		s.ErrorIs(err, errEndedFirst, length)
		s.Empty(got, length)
		s.Equal(1, checks, length)
	}
}
