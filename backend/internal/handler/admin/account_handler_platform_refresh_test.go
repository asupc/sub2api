//go:build unit

package admin

import (
	"context"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestRefreshSingleAccountDoesNotFallBackToAnthropicForIntegratedPlatforms(t *testing.T) {
	for _, platform := range []string{service.PlatformWorkbuddy, service.PlatformQoder, service.PlatformTrae} {
		t.Run(platform, func(t *testing.T) {
			h := &AccountHandler{}
			updated, warning, err := h.refreshSingleAccount(context.Background(), &service.Account{
				ID: 1, Platform: platform, Type: service.AccountTypeOAuth,
				Credentials: map[string]any{"refresh_token": "test-token"},
			})
			require.Nil(t, updated)
			require.Empty(t, warning)
			require.EqualValues(t, http.StatusBadRequest, infraerrors.Code(err))
			require.Equal(t, "PLATFORM_REFRESH_UNSUPPORTED", infraerrors.Reason(err))
		})
	}
}
