package api

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

var errReadFailed = errors.New("the read failed")

func found(name string) func() (store.RouterConfig, error) {
	return func() (store.RouterConfig, error) { return store.RouterConfig{Name: name}, nil }
}

func failing(err error) func() (store.RouterConfig, error) {
	return func() (store.RouterConfig, error) { return store.RouterConfig{}, err }
}

// A read by ID that failed does not stop a config named by its name from being found.
func TestAConfigIsFoundByNameWhenTheReadByIDFails(t *testing.T) {
	config, err := routerConfigByIDOrName(failing(errReadFailed), found("support"))

	require.NoError(t, err)
	require.Equal(t, "support", config.Name)
}

// A read by ID that failed is never taken for a miss.
func TestAFailedReadByIDIsTheAnswerWhenTheNameFindsNothing(t *testing.T) {
	_, err := routerConfigByIDOrName(failing(errReadFailed), failing(store.ErrNoRouterConfig))

	require.ErrorIs(t, err, errReadFailed)
	require.NotErrorIs(t, err, store.ErrNoRouterConfig)
}

func TestAConfigNeitherReadFindsIsAMiss(t *testing.T) {
	_, err := routerConfigByIDOrName(failing(store.ErrNoRouterConfig), failing(store.ErrNoRouterConfig))

	require.ErrorIs(t, err, store.ErrNoRouterConfig)
}

func TestAFailedReadByNameAfterAMissByIDIsTheAnswer(t *testing.T) {
	_, err := routerConfigByIDOrName(failing(store.ErrNoRouterConfig), failing(errReadFailed))

	require.ErrorIs(t, err, errReadFailed)
}

func TestAConfigFoundByIDIsNotLookedUpByName(t *testing.T) {
	config, err := routerConfigByIDOrName(found("by-id"), func() (store.RouterConfig, error) {
		t.Fatal("the name was asked")
		return store.RouterConfig{}, nil
	})

	require.NoError(t, err)
	require.Equal(t, "by-id", config.Name)
}
