package live

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mihakralj/vyview/internal/collect"
	"github.com/mihakralj/vyview/internal/ring"
	"github.com/mihakralj/vyview/internal/system"
)

func TestWANUsesOnlyDefaultRouteInterface(t *testing.T) {
	store := ring.NewStore(10)
	p := NewProvider(store)
	s := collect.InterfaceSnapshot{Interfaces: []collect.Interface{
		{Name: "lan", LinkUp: true, State: "Up"}, {Name: "uplink", LinkUp: true, State: "Up"},
	}}
	for _, withRoute := range []bool{false, true} {
		if withRoute {
			s.DefaultRoute = &collect.DefaultRoute{IfName: "uplink", Gateway: "203.0.113.1"}
		}
		store.Record(time.Now(), system.Snapshot{}, s)
		page, err := p.Page(context.Background(), "/internet", "live", "")
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, sec := range page.Sections {
			if sec.ID == "link" {
				found = true
				if len(sec.Records) == 0 || !strings.Contains(sec.Records[0].Name, "uplink") {
					t.Fatal("link section not scoped to the default route")
				}
			}
		}
		if found != withRoute {
			t.Fatalf("link section visible=%t, default route present=%t", found, withRoute)
		}
	}
}
