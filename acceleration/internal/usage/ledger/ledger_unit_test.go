package ledger_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
)

func TestMigrateLockKeyMatchesReferenceVector(t *testing.T) {
	require.Equal(t, int64(795438646132760815), ledger.MigrateLockKey())
}
