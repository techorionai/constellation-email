package memory_test

import (
	"testing"

	"github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
	"github.com/techorionai/constellation-email/internal/ports/inbound/inboundtest"
	"github.com/techorionai/constellation-email/internal/ports/inboundcontent/inboundcontenttest"
)

// U18: the contract suite of the store port with the memory adapter. S1 to S8
// pass.
func TestU18_StoreContractSuite(t *testing.T) {
	inboundtest.Run(t, inboundtest.Harness{
		New: func(*testing.T) inbound.Store { return memory.NewInbound() },
		Row: func(_ *testing.T, s inbound.Store, id string) (inboundtest.Row, bool) {
			r, ok := s.(*memory.Inbound).Row(id)
			return inboundtest.Row{State: r.State, FailureCode: r.FailureCode, Attempts: r.Attempts, NextAttempt: r.NextAttempt, HasRaw: r.HasRaw}, ok
		},
	})
}

// U7: the contract suite of the content port with the memory fetcher. F1 to F7
// pass.
func TestU7_ContentContractSuite(t *testing.T) {
	c := memory.NewContent()
	inboundcontenttest.Run(t, inboundcontenttest.Harness{
		Fetcher:  c,
		Put:      func(_ *testing.T, data []byte) domain.ContentRef { return c.Put(data) },
		Missing:  func(*testing.T) domain.ContentRef { return c.Missing() },
		Foreign:  func(*testing.T) []domain.ContentRef { return c.Foreign() },
		Requests: c.Requests,
		Served:   c.Served,
		Stop: func(*testing.T) func() {
			c.SetStopped(true)
			return func() { c.SetStopped(false) }
		},
	})
}
