package auth_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xeptore/tidalgram/internal/tidal/auth"
)

type loginTransport string

func (body loginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{ //nolint:exhaustruct_v5
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(string(body))),
		Request:    req,
	}, nil
}

const validLoginTransport loginTransport = `{
	"deviceCode":"device",
	"userCode":"user",
	"verificationUri":"link.tidal.com",
	"expiresIn":60,
	"interval":30
}`

func TestLoginWorkerExitsWhenCallerDoesNotReceive(t *testing.T) {
	t.Parallel()

	logger := zerolog.Nop()
	client, err := auth.New(logger, t.TempDir(), validLoginTransport)
	require.NoError(t, err)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		_, result, err := client.InitiateLoginFlow(ctx, logger)
		require.NoError(t, err)

		cancel()
		synctest.Wait()
		assert.Len(t, result, 1)
		select {
		case err := <-result:
			require.ErrorIs(t, err, context.Canceled)
		default:
			t.Fatal("canceled login did not publish its result")
		}
		_, open := <-result
		require.False(t, open)
	})
}

func TestLoginWorkerDistinguishesCallerDeadlineFromLinkExpiry(t *testing.T) {
	t.Parallel()

	logger := zerolog.Nop()
	client, err := auth.New(logger, t.TempDir(), validLoginTransport)
	require.NoError(t, err)

	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    error
	}{
		{name: "caller deadline", timeout: time.Second, want: context.DeadlineExceeded},
		{name: "device link expiry", timeout: 2 * time.Minute, want: auth.ErrLoginLinkExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()
				_, result, err := client.InitiateLoginFlow(ctx, logger)
				require.NoError(t, err)

				require.ErrorIs(t, <-result, tc.want)
			})
		})
	}
}

func TestLoginRejectsInvalidPollingInterval(t *testing.T) {
	t.Parallel()

	logger := zerolog.Nop()
	response := `{"expiresIn":60,"interval":0,"verificationUri":"link.tidal.com","userCode":"test-code"}`
	client, err := auth.New(logger, t.TempDir(), loginTransport(response))
	require.NoError(t, err)

	link, result, err := client.InitiateLoginFlow(t.Context(), logger)
	require.ErrorContains(t, err, "invalid device authorization interval")
	assert.Nil(t, link)
	assert.Nil(t, result)
}
