package composeimport

import (
	"bytes"
	"errors"
	"io"

	"go.yaml.in/yaml/v4"
)

// Decoding a mapping into a map compares every key with every other, so a huge
// one costs most of a minute, and an alias pays it again each time.
const (
	// maxMappingKeys bounds one mapping. The largest legitimate one is a
	// service's environment or labels, capped lower.
	maxMappingKeys = 2500
	// maxDecodeCost bounds the sum of keys squared over every mapping as
	// decoded, aliases included: about half a second of comparisons.
	maxDecodeCost = 40_000_000
)

// yamlCost measures a node tree without decoding it.
type yamlCost struct {
	keys map[*yaml.Node]int // the keys a node brings through `<<`
	cost map[*yaml.Node]int // saturating at just over maxDecodeCost
	over bool
}

// merged is how many keys `<<: n` adds, as far as just past the cap. Cached, as
// many mappings may merge one long list.
func (y *yamlCost) merged(n *yaml.Node) int {
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return 0
		}
		n = n.Alias
	}
	if total, ok := y.keys[n]; ok {
		return total
	}
	y.keys[n] = 0 // an anchor that merges itself ends here
	total := 0
	switch n.Kind {
	case yaml.SequenceNode: // `<<: [*a, *b]`
		for _, item := range n.Content {
			if total += y.merged(item); total > maxMappingKeys {
				break
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content) && total <= maxMappingKeys; i += 2 {
			if n.Content[i].Value == "<<" {
				total += y.merged(n.Content[i+1])
				continue
			}
			total++
		}
	}
	y.keys[n] = total
	return total
}

// of is what decoding n costs. Each node is measured once, however often it is
// aliased, but every alias is charged for it.
func (y *yamlCost) of(n *yaml.Node) int {
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return 0
		}
		n = n.Alias
	}
	if c, ok := y.cost[n]; ok {
		return c
	}
	y.cost[n] = 0
	c := 0
	if n.Kind == yaml.MappingNode {
		size := y.merged(n)
		if size > maxMappingKeys {
			y.over = true
			size = maxMappingKeys
		}
		c = size * size
	}
	for _, child := range n.Content {
		if y.over {
			break
		}
		if c = min(c+y.of(child), maxDecodeCost+1); c > maxDecodeCost {
			y.over = true
		}
	}
	y.cost[n] = c
	return c
}

// checkMappings refuses a file too costly to decode, from a node-only parse,
// which is linear, before anything decodes it into maps.
func checkMappings(compose string) error {
	dec := yaml.NewDecoder(bytes.NewReader([]byte(compose)))
	y := &yamlCost{keys: map[*yaml.Node]int{}, cost: map[*yaml.Node]int{}}
	total := 0
	for docs := 0; ; docs++ {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return inputErrorf("failed to parse %s: %v", composeFile, err)
		}
		if docs >= maxDocuments {
			return inputErrorf("at most %d YAML documents", maxDocuments)
		}
		if total += y.of(&doc); y.over || total > maxDecodeCost {
			return inputErrorf("%s", errTooLarge)
		}
	}
}
