package inference

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// An entity's images reach Layer as a reference set, so Layer decides how to
// apply them for each model (reference images, a LoRA, prompt text) and the
// entity shows in the Layer app. Layer's API cannot change a set's files, so
// each version of an entity has a set of its own. The plugin reports the set
// to orc as the entity's resource, with a key of what it was made from, and
// orc passes it back: the set is reused while the key matches, and Layer is
// never asked to find it.
//
// Layer gives a model the set's name as the reference's anchor, and its
// description as prompt text when no file applies, so the name is the
// entity's own and the description is its prompt; the key goes in neither.

// Entity is the part of an entity input a reference set is made from.
type Entity struct {
	// Node is the entity's address, entity.yeti.
	Node string

	// Key names this version of the entity's set: its category and images.
	// The entity's prompt goes into each run's prompt, not into the set.
	Key string

	// Category is the reference set category its type maps to.
	Category string

	// Files are the entity's images, in a stable order.
	Files []File

	// Prompt describes the entity, for models that read the set as text.
	Prompt string

	// Resource is the set orc recorded for the entity, if any.
	Resource *Resource
}

// RecordedSet returns the set orc recorded for this version of the entity:
// one made from the same key.
func (e Entity) RecordedSet() (uuid.UUID, bool) {
	if e.Resource == nil || e.Resource.Key != e.Key {
		return uuid.Nil, false
	}

	id, err := uuid.Parse(e.Resource.ID)

	return id, err == nil
}

// ReferenceSets returns the reference set for an entity, creating it when it
// does not exist yet.
type ReferenceSets func(Entity) (uuid.UUID, error)

// SetName is the reference set's name: the entity's name, which models read
// as the reference's anchor.
func (e Entity) SetName() string {
	_, name, _ := strings.Cut(e.Node, ".")

	return name
}

// SetDescription is the entity's prompt, which models read when they apply
// the set as text. An entity without one gets none.
func (e Entity) SetDescription() string {
	return e.Prompt
}

// EntityFor reads an entity input, or reports false when it has no images.
func EntityFor(in Input) (Entity, bool) {
	var files []File
	for _, ref := range entityRefs(in) {
		if f, ok := fileFor(in, ref); ok && strings.HasPrefix(f.MediaType, "image/") && !slices.ContainsFunc(files, func(g File) bool { return g.Ref == f.Ref }) {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return Entity{}, false
	}

	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Ref, b.Ref) })

	return Entity{
		Node:     in.Node,
		Key:      entityKey(in, files),
		Category: Category(in.EntityType),
		Files:    files,
		Prompt:   in.Prompt,
		Resource: in.Resource,
	}, true
}

// Category maps an ORC entity type to a Layer reference set category.
func Category(entityType string) string {
	switch entityType {
	case "character", "creature", "person", "mascot":
		return "character"
	case "object", "prop", "item", "product", "vehicle", "weapon":
		return "object"
	case "location", "scene", "environment", "background", "level":
		return "scene"
	case "effect", "vfx":
		return "effect"
	}

	return "general"
}

// entityKey is twelve hex digits of a hash of what the set is made from.
func entityKey(in Input, files []File) string {
	h := sha256.New()
	fmt.Fprintf(h, "category %s\n", Category(in.EntityType))
	for _, f := range files {
		fmt.Fprintf(h, "file %s\n", f.Ref)
	}

	return hex.EncodeToString(h.Sum(nil))[:12]
}
