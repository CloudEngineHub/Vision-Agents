package store

import (
	"crypto/sha256"
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCredentialLockKeyMatchesReferenceVectors(t *testing.T) {
	require.Equal(t, advisoryLockKey{1351661655, -230882561}, credentialLockKey(credentialLockNamespace, "acme-app", "slack"))
	require.Equal(t, advisoryLockKey{1177403404, -2022610380}, credentialLockKey(oauthClientLockNamespace, "acme-app", "slack"))
	require.Equal(t, advisoryLockKey{1537814344, 1070158802}, credentialLockKey(providerAppLockNamespace, "acme-app", "slack"))
	require.Equal(t, advisoryLockKey{1812617421, -293212027}, credentialLockKey(settleLockNamespace, "acme-app", "slack"))

	cClass, cObj := CredentialLockKey("acme-app", "slack")
	require.Equal(t, advisoryLockKey{1351661655, -230882561}, advisoryLockKey{cClass, cObj})
	oClass, oObj := OAuthClientLockKey("acme-app", "slack")
	require.Equal(t, advisoryLockKey{1177403404, -2022610380}, advisoryLockKey{oClass, oObj})
}

func TestCredentialLockKeySeparatesNamespaces(t *testing.T) {
	namespaces := []int32{
		credentialLockNamespace,
		oauthClientLockNamespace,
		providerAppLockNamespace,
		settleLockNamespace,
	}
	seen := make(map[advisoryLockKey]int32, len(namespaces))
	for _, ns := range namespaces {
		key := credentialLockKey(ns, "acme-app", "slack")
		require.GreaterOrEqual(t, uint32(key.classID), advisoryLockClassBase)
		require.Positive(t, key.classID)
		prev, dup := seen[key]
		require.False(t, dup, "namespace %d collided with %d", ns, prev)
		seen[key] = ns
	}
}

func TestCredentialLockKeyFramesBoundariesAndNULBytes(t *testing.T) {
	require.NotEqual(t, credentialLockKey(credentialLockNamespace, "a", "bc"), credentialLockKey(credentialLockNamespace, "ab", "c"))
	require.NotEqual(t, credentialLockKey(credentialLockNamespace, "a\x00b", "c"), credentialLockKey(credentialLockNamespace, "a", "b\x00c"))
	require.NotEqual(t, credentialLockKey(credentialLockNamespace, "", "a"), credentialLockKey(credentialLockNamespace, "a", ""))
	require.NotEqual(t, credentialLockKey(credentialLockNamespace, "a", "b"), credentialLockKey(credentialLockNamespace, "b", "a"))
}

func TestCredentialLockKeySeparatesFormer32BitCollision(t *testing.T) {
	const (
		customerA, idA = "tenant-0", "conn-13586"
		customerB, idB = "tenant-1", "conn-18767"
	)
	oldA := sha256.Sum256([]byte(customerA + "\x00" + idA))
	oldB := sha256.Sum256([]byte(customerB + "\x00" + idB))
	require.Equal(t, uint32(0xb76be911), binary.BigEndian.Uint32(oldA[:4]))
	require.Equal(t, binary.BigEndian.Uint32(oldA[:4]), binary.BigEndian.Uint32(oldB[:4]))

	keyA := credentialLockKey(credentialLockNamespace, customerA, idA)
	keyB := credentialLockKey(credentialLockNamespace, customerB, idB)
	require.Equal(t, advisoryLockKey{1978376872, -2101069027}, keyA)
	require.Equal(t, advisoryLockKey{1510461466, -1824899817}, keyB)
	require.NotEqual(t, keyA, keyB)
	require.NotEqual(t, keyA.objID, keyB.objID)
}
