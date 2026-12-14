//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAttributionRequestWriter(t *testing.T) {
	repo := &openAIRecordUsageLogRepoStub{}
	record := &TokenAttribution{V: 1, State: "partial", Session: "one"}
	writeUsageLogBestEffort(WithTokenAttribution(context.Background(), record), repo, &UsageLog{}, "test")
	require.Equal(t, record, repo.lastLog.Attribution)
}

func TestAttributionBatchWriter(t *testing.T) {
	jobs := newFakeBatchImageRepository()
	job := testSettlingBatchImageJob("imgbatch_attribution")
	jobs.jobs[job.BatchID] = job
	logs := &openAIRecordUsageLogRepoStub{}
	svc := &BatchImageSettlementService{Repo: jobs, BillingRepo: &fakeBatchImageBillingRepo{}, Pricing: &fakeBatchImagePricingResolver{unitPrice: 0.25}, UsageLogRepo: logs}
	_, err := svc.Settle(context.Background(), job.BatchID)
	require.NoError(t, err)
	require.Equal(t, UnavailableAttribution("batch_image"), logs.lastLog.Attribution)
}

func TestAttributionLiveWriter(t *testing.T) {
	record := &LiveCallRecord{CallID: "call", CallHash: hashLiveCallID("call"), AccountID: 1, APIKeyID: 2, UserID: 3, LeaseID: "lease", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), Controller: LiveControllerPending}
	store := &liveTestStore{}
	require.NoError(t, store.SaveLiveCall(context.Background(), record, time.Hour))
	logs := &liveTestUsageRepo{}
	svc := &OpenAIGatewayService{cache: store, concurrencyService: NewConcurrencyService(&liveTestConcurrencyCache{}), usageLogRepo: logs}
	svc.finalizeLiveCall(record)
	require.Len(t, logs.logs, 1)
	require.Equal(t, UnavailableAttribution("live_finalisation"), logs.logs[0].Attribution)
}
