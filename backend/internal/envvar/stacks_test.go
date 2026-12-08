package envvar_test

import (
	"context"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/dbtx"
	"github.com/Nickpap21/toft/backend/internal/envvar"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recorder struct{ services, environments []string }

func (r *recorder) RecordStored(_ context.Context, id string) { r.services = append(r.services, id) }
func (r *recorder) RecordEnvironment(_ context.Context, id string) {
	r.environments = append(r.environments, id)
}

// A write to a service's variables records its compose findings, one to an
// environment's records the environment's stacks; a write inside a
// transaction records nothing (the caller records after the commit), and
// neither does a refused write.
func TestWritesRecordComposeStacks(t *testing.T) {
	api := newReplaceAPI(t)
	rec := &recorder{}
	api.svc.WithStacks(rec)
	ctx := context.Background()
	svcID, envID := api.scopes[0].id, api.scopes[1].id

	_, err := api.svc.Upsert(ctx, svcID, "", envvar.UpsertInput{Key: "A", Value: "1"})
	require.NoError(t, err)
	require.NoError(t, api.svc.Delete(ctx, svcID, "A"))
	_, err = api.svc.Environment().Upsert(ctx, envID, "", envvar.UpsertInput{Key: "B", Value: "2"})
	require.NoError(t, err)
	_, err = api.svc.Upsert(ctx, svcID, "", envvar.UpsertInput{Key: "BAD KEY", Value: "1"})
	require.Error(t, err)
	require.NoError(t, dbtx.NewRunner(api.db).InTx(ctx, func(ctx context.Context) error {
		_, err := api.svc.Upsert(ctx, svcID, "", envvar.UpsertInput{Key: "C", Value: "3"})
		return err
	}))

	assert.Equal(t, []string{svcID, svcID}, rec.services)
	assert.Equal(t, []string{envID}, rec.environments)
}
