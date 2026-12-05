package collect

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The agent runs in a container with the host filesystem mounted at Root, so the
// cloud-init instance-id file must be read from under Root. Reading it from the
// container's own filesystem always failed and sent every capture to IMDS.
func TestInstanceIDSource(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hostFile bool
		want     string
		wantIMDS int32
	}{
		{name: "host file present: read it, no IMDS call", hostFile: true, want: "i-from-file\n", wantIMDS: 0},
		{name: "host file absent: fall back to IMDS", hostFile: false, want: "i-from-imds\n", wantIMDS: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var imdsHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/latest/api/token":
					w.Header().Set("X-aws-ec2-metadata-token-ttl-seconds", "21600")
					fmt.Fprint(w, "token")
				case "/latest/meta-data/instance-id":
					imdsHits.Add(1)
					fmt.Fprint(w, "i-from-imds")
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			root, dest := t.TempDir(), t.TempDir()
			if tc.hostFile {
				dir := filepath.Join(root, "var/lib/cloud/data")
				require.NoError(t, os.MkdirAll(dir, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "instance-id"), []byte("i-from-file\n"), 0o644))
			}
			acc := &Accessor{
				cfg:    Config{Root: root, Destination: dest, CommandTimeout: 5 * time.Second},
				ctx:    context.Background(),
				logger: logr.Discard(),
				imds:   imds.New(imds.Options{Endpoint: srv.URL}),
			}

			require.NoError(t, (&Instance{}).Collect(acc))

			got, err := os.ReadFile(filepath.Join(dest, "system/instance-id.txt"))
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
			assert.Equal(t, tc.wantIMDS, imdsHits.Load())
		})
	}
}
