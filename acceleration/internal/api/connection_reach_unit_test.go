package api

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A request with no customer is refused before any connection is read, as on the base.
func TestAReachOfAConnectionWithoutACustomerIsRefused(t *testing.T) {
	_, err := (&Server{}).reachableConnection(t.Context(), "any")

	require.Equal(t, errMissingCustomer, err)
}
