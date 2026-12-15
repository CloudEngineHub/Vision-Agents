package api

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// readSpecList is the list under key at the root of the rendered spec.
func readSpecList(t *testing.T, key string) []map[string]any {
	rendered, err := Spec()
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, yaml.Unmarshal(rendered, &document))
	items, _ := document[key].([]any)
	var list []map[string]any
	for _, item := range items {
		list = append(list, item.(map[string]any))
	}
	return list
}

func findByKey(list []map[string]any, key, value string) map[string]any {
	for _, item := range list {
		if item[key] == value {
			return item
		}
	}
	return nil
}

// The docs page gets each code and its status from the spec.
func TestTheSpecListsTheErrorCodesWithTheirStatus(t *testing.T) {
	codes := readSpecList(t, "x-error-codes")

	require.Equal(t, 409, findByKey(codes, "code", "no_limit")["status"])
	require.NotEmpty(t, findByKey(codes, "code", "no_limit")["description"])
	require.NotNil(t, findByKey(codes, "code", "content_filtered"))
	require.NotContains(t, findByKey(codes, "code", "content_filtered"), "status", "no error response contains it")
	for _, code := range []string{"key_refused", "refused"} {
		require.NotNil(t, findByKey(codes, "code", code), "a model call can have %s", code)
		require.NotContains(t, findByKey(codes, "code", code), "status", "no error response contains %s", code)
	}
	for _, code := range []string{"credit_not_found", "panic", "sku_in_use"} {
		require.Nil(t, findByKey(codes, "code", code), "%s is not an error code that a user of the API gets", code)
	}
}

func TestTheSpecListsTheErrorCodesByStatusThenStoredCodesLast(t *testing.T) {
	codes := readSpecList(t, "x-error-codes")

	require.NotEmpty(t, codes)
	lastStatus, seenStoredCode := 0, false
	for _, item := range codes {
		status, hasStatus := item["status"].(int)
		if !hasStatus {
			seenStoredCode = true
			continue
		}
		require.False(t, seenStoredCode, "%s has a status and follows a code with status 0", item["code"])
		require.GreaterOrEqual(t, status, lastStatus, item["code"])
		lastStatus = status
	}
	require.True(t, seenStoredCode)
}

// The docs page gets the table of the types from the spec.
func TestTheSpecListsEachErrorTypeWithItsStatusAndDefaultCode(t *testing.T) {
	types := readSpecList(t, "x-error-types")

	require.Len(t, types, 15)
	require.Equal(t, map[string]any{"type": "payment_required", "status": 402, "code": "payment_required"},
		findByKey(types, "type", "payment_required"))
	require.Equal(t, map[string]any{"type": "internal", "status": 500, "code": "internal_error"},
		findByKey(types, "type", "internal"))
}

// The docs page lists the default code of a type in the group of the status of that type.
func TestTheDefaultCodeOfATypeHasTheStatusOfTheType(t *testing.T) {
	codes := readSpecList(t, "x-error-codes")
	for _, errorType := range readSpecList(t, "x-error-types") {
		code := findByKey(codes, "code", errorType["code"].(string))
		require.NotNil(t, code, "%s is not in x-error-codes", errorType["code"])
		require.Equal(t, errorType["status"], code["status"], errorType["code"])
	}
}

func TestTheCodeFieldLinksToTheErrorCodesPage(t *testing.T) {
	rendered, err := Spec()
	require.NoError(t, err)
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Description string `yaml:"description"`
				} `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(rendered, &document))
	description := document.Components.Schemas["ErrorDetail"].Properties["code"].Description

	require.Contains(t, description, "https://getstream.io/agents/docs/api/errors/")
}
