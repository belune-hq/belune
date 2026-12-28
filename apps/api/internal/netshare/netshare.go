// Package netshare holds the rules of network sharing: an application (the child)
// that runs inside another application's (the parent's) network namespace. The two
// share one address and one port space, which is where every rule here comes from.
package netshare

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/proxy"
	"github.com/belune-hq/belune/internal/store/generated"
)

// RefusalError is a change the shared network does not allow. Its message is for
// the person who asked.
type RefusalError struct{ msg string }

func (e *RefusalError) Error() string { return e.msg }

// Refusal is the wording every endpoint uses for something neither end of a shared
// network can have, so it cannot drift between them.
func Refusal(what string) string {
	return "this application shares its network with another, and neither end of a shared network can have " +
		what + "; clear the network parent first"
}

// ChildRefusal is for what only the child cannot have, because it is the parent's.
func ChildRefusal(parent, what, instead string) string {
	return fmt.Sprintf("this application runs inside %s's network, so it cannot have %s; %s", parent, what, instead)
}

// Member is one application of a shared network with its domains.
type Member struct {
	App     generated.Application
	Domains []generated.Domain
}

// Group is a parent and the children asked to run inside its network.
type Group struct {
	Parent   Member
	Children []Member
}

// Querier is what Load reads.
type Querier interface {
	GetApplication(ctx context.Context, id pgtype.UUID) (generated.Application, error)
	ListDomainsByApplication(ctx context.Context, applicationID pgtype.UUID) ([]generated.Domain, error)
	ListNetworkChildren(ctx context.Context, parentID pgtype.UUID) ([]generated.Application, error)
}

// LoadMember reads one application with its domains.
func LoadMember(ctx context.Context, q Querier, app generated.Application) (Member, error) {
	domains, err := q.ListDomainsByApplication(ctx, app.ID)
	if err != nil {
		return Member{}, fmt.Errorf("listing domains of %s: %w", app.Name, err)
	}
	return Member{App: app, Domains: domains}, nil
}

// Load reads the group whose parent is parentID. Children are those whose SETTING
// names the parent: the rules are about what was asked for.
func Load(ctx context.Context, q Querier, parentID pgtype.UUID) (Group, error) {
	parent, err := q.GetApplication(ctx, parentID)
	if err != nil {
		return Group{}, fmt.Errorf("reading the network parent: %w", err)
	}
	var g Group
	if g.Parent, err = LoadMember(ctx, q, parent); err != nil {
		return Group{}, err
	}
	apps, err := q.ListNetworkChildren(ctx, parentID)
	if err != nil {
		return Group{}, fmt.Errorf("listing network children: %w", err)
	}
	for _, a := range apps {
		if a.NetworkParentID != parentID {
			continue
		}
		m, err := LoadMember(ctx, q, a)
		if err != nil {
			return Group{}, err
		}
		g.Children = append(g.Children, m)
	}
	return g, nil
}

// ports are what a child is reached on: its own container_port, and the port each
// of its domains resolves to.
func (m Member) ports() []int32 {
	var out []int32
	if p := m.App.ContainerPort; p.Valid && p.Int32 > 0 {
		out = append(out, p.Int32)
	}
	for _, d := range m.Domains {
		out = append(out, proxy.ResolveUpstreamPort(d.ContainerPort, m.App.ContainerPort))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Collision is one port claimed twice.
type Collision struct {
	Message string
	// Children indexes Group.Children: the one that meets a parent domain, or the
	// two that meet each other. The collision exists only with all of them.
	Children []int
}

// Conflicts lists every port claimed twice: by a parent domain and a child (the
// domain would reach the child while being labelled, and health-checked, as the
// parent), or by two children (only one of them can listen on it).
func (g Group) Conflicts() []Collision {
	parentDomains := map[int32]string{}
	for _, d := range g.Parent.Domains {
		parentDomains[proxy.ResolveUpstreamPort(d.ContainerPort, g.Parent.App.ContainerPort)] = d.Hostname
	}
	owner := map[int32]int{}
	var out []Collision
	for i, c := range g.Children {
		for _, p := range c.ports() {
			if host, ok := parentDomains[p]; ok {
				out = append(out, Collision{fmt.Sprintf("port %d is used by both the domain %s on %s and by %s, which share one network",
					p, host, g.Parent.App.Name, c.App.Name), []int{i}})
			}
			if other, ok := owner[p]; ok {
				out = append(out, Collision{fmt.Sprintf("port %d is used by both %s and %s, which share one network",
					p, g.Children[other].App.Name, c.App.Name), []int{other, i}})
				continue
			}
			owner[p] = i
		}
	}
	return out
}

// Collisions is the messages of Conflicts.
func (g Group) Collisions() []string {
	var out []string
	for _, c := range g.Conflicts() {
		out = append(out, c.Message)
	}
	return out
}

// Added returns the entries of after that before did not have.
func Added(before, after []string) []string {
	var out []string
	for _, a := range after {
		if !slices.Contains(before, a) {
			out = append(out, a)
		}
	}
	return out
}

// CheckChange refuses a change to app's port or domains that would CREATE a port
// collision in its shared network. mutate applies the proposed change to a copy of
// app's member. An application that shares nothing is never refused.
func CheckChange(ctx context.Context, q Querier, app generated.Application, mutate func(*Member)) error {
	parentID := app.ID
	if app.NetworkParentID.Valid {
		parentID = app.NetworkParentID
	}
	g, err := Load(ctx, q, parentID)
	if err != nil {
		return err
	}
	if len(g.Children) == 0 {
		return nil
	}
	before := g.Collisions()
	apply := func(m *Member) {
		m.Domains = slices.Clone(m.Domains)
		mutate(m)
	}
	if g.Parent.App.ID == app.ID {
		apply(&g.Parent)
	}
	for i := range g.Children {
		if g.Children[i].App.ID == app.ID {
			apply(&g.Children[i])
		}
	}
	if added := Added(before, g.Collisions()); len(added) > 0 {
		return &RefusalError{msg: strings.Join(added, "; ")}
	}
	return nil
}
