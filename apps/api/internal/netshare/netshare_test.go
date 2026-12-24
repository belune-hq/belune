package netshare

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"

	"github.com/belune-hq/belune/internal/store/generated"
)

func port(p int32) pgtype.Int4 { return pgtype.Int4{Int32: p, Valid: true} }

func TestCollisions(t *testing.T) {
	g := Group{
		Parent: Member{App: generated.Application{Name: "vpn"}, Domains: []generated.Domain{{Hostname: "vpn.test"}}}, // 8080 default
		Children: []Member{
			{App: generated.Application{Name: "a", ContainerPort: port(8080)}},
			{App: generated.Application{Name: "b", ContainerPort: port(9000)}},
			{App: generated.Application{Name: "c"}, Domains: []generated.Domain{{ContainerPort: port(9000)}}},
			{App: generated.Application{Name: "no-port"}},
			{App: generated.Application{Name: "no-port-either"}},
		},
	}
	got := g.Collisions()
	assert.Len(t, got, 2, "%v", got)
	assert.Contains(t, got[0], "port 8080 is used by both the domain vpn.test on vpn and by a")
	assert.Contains(t, got[1], "port 9000 is used by both b and c")
}
