//go:build unit

package repository

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUpstreamChannelPriceImportTransaction(t *testing.T) {
	stamp := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	channel := &service.Channel{ID: 7, UpdatedAt: stamp}
	account := &service.Account{ID: 9, Credentials: map[string]any{}, Extra: map[string]any{service.UpstreamModelSyncCatalogKey: map[string]any{}}}
	const recipient = "billing@example.invalid"
	price := 0.000002
	candidates := []service.ChannelModelPricing{
		{Platform: service.PlatformOpenAI, Models: []string{"covered-v2"}, BillingMode: service.BillingModeToken, InputPrice: &price, OutputPrice: &price},
		{Platform: service.PlatformOpenAI, Models: []string{"new-v2"}, BillingMode: service.BillingModeToken, InputPrice: &price, OutputPrice: &price},
	}
	for _, tc := range []struct {
		name    string
		stale   bool
		covered bool
		outbox  bool
	}{
		{name: "new price and email enqueue are committed together"},
		{name: "an outbox failure rolls back the price", outbox: true},
		{name: "an editor's newer revision is preserved", stale: true},
		{name: "manual wildcard or exact pricing never generates email", covered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, mock := newChannelModelPricingTimePricingRepo(t)
			mock.ExpectBegin()
			channelRows := sqlmock.NewRows([]string{"name"})
			if !tc.stale {
				channelRows.AddRow("test")
			}
			mock.ExpectQuery(regexp.QuoteMeta(`SELECT name FROM channels WHERE id=$1 AND updated_at=$2 AND status='active' FOR UPDATE`)).
				WithArgs(channel.ID, stamp).WillReturnRows(channelRows)
			if !tc.stale {
				mock.ExpectQuery(`SELECT id FROM accounts WHERE .* FOR SHARE`).
					WithArgs(account.ID, `{}`, `{}`, channel.ID).
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(account.ID))
				prices := sqlmock.NewRows([]string{"platform", "models"}).AddRow(service.PlatformOpenAI, []byte(`["covered-*"]`))
				if tc.covered {
					prices.AddRow(service.PlatformOpenAI, []byte(`["new-v2"]`))
				}
				mock.ExpectQuery(`SELECT platform, models FROM channel_model_pricing`).WithArgs(channel.ID).WillReturnRows(prices)
				if !tc.covered {
					mock.ExpectQuery(`INSERT INTO channel_model_pricing .* RETURNING id, created_at, updated_at`).
						WithArgs(channel.ID, service.PlatformOpenAI, []byte(`["new-v2"]`), service.BillingModeToken, price, price, nil, nil, nil, nil, nil, nil, nil, "{}", nil, nil, nil, nil).
						WillReturnRows(sqlmock.NewRows([]string{"id", "created_at", "updated_at"}).AddRow(55, stamp, stamp))
					mock.ExpectExec(`UPDATE channels SET updated_at`).WithArgs(channel.ID).WillReturnResult(sqlmock.NewResult(0, 1))
					expect := mock.ExpectExec(`INSERT INTO channel_model_pricing_notices`).WithArgs(recipient, "test", sqlmock.AnyArg())
					if tc.outbox {
						expect.WillReturnError(errors.New("email outbox write failed"))
					} else {
						expect.WillReturnResult(sqlmock.NewResult(1, 1))
					}
				}
			}
			if tc.outbox {
				mock.ExpectRollback()
			} else {
				mock.ExpectCommit()
			}
			changed, err := repo.AppendUpstreamModelPricing(context.Background(), channel, account, candidates, recipient)
			if tc.outbox {
				require.ErrorContains(t, err, "email outbox write failed")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, !tc.stale && !tc.covered && !tc.outbox, changed)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestUpstreamChannelPriceAvoidsStaleEditorReplacement(t *testing.T) {
	repo, mock := newChannelModelPricingTimePricingRepo(t)
	stamp := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	channel := &service.Channel{ID: 7, Name: "test", ExpectedUpdatedAt: &stamp, ModelPricing: []service.ChannelModelPricing{}}
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE channels SET .* WHERE id = \$10 AND updated_at = \$11`).
		WithArgs(channel.Name, "", "", sqlmock.AnyArg(), "", false, "", sqlmock.AnyArg(), false, channel.ID, stamp).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	require.ErrorIs(t, repo.Update(context.Background(), channel), service.ErrChannelRevisionConflict)
	require.NoError(t, mock.ExpectationsWereMet())
}
