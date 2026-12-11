package extensionpb_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gcx and the SDK are separate modules, so each has its own generated copy of
// the protocol. They must match, or gcx and extensions disagree on the wire.
func TestMatchesSDKCopy(t *testing.T) {
	sdk := filepath.Join("..", "..", "..", "extsdk", "internal", "extensionpb")
	for _, name := range []string{"extension.pb.go", "extension_grpc.pb.go"} {
		ours, err := os.ReadFile(name)
		require.NoError(t, err)
		theirs, err := os.ReadFile(filepath.Join(sdk, name))
		require.NoError(t, err)
		assert.Equal(t, string(theirs), string(ours), "%s differs from the SDK copy; run 'mise run generate:extsdk'", name)
	}
}
