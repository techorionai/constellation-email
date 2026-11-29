package services_test

import (
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/adapters/sesnotify"
	snsadapter "github.com/techorionai/constellation-email/internal/adapters/sns"
	"github.com/techorionai/constellation-email/internal/ports/providernotices/noticestest"
	"github.com/techorionai/constellation-email/resources/test/snstest"
)

// U4: the notification contract suite with the SNS decoder and the SES
// notification decoder joined, as the composition root joins them. N1 to N17
// pass.
func TestU4_NoticesContractSuite(t *testing.T) {
	srv := snstest.New(t)
	dec, err := snsadapter.New(
		snsadapter.Config{TopicARNs: []string{snstest.TopicARN}, MaxAge: time.Hour}, sesnotify.New(sesnotify.WithInbound(snstest.InboundBucket, snstest.InboundPrefix)), srv.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	noticestest.Run(t, srv.NoticesHarness(dec))
}
