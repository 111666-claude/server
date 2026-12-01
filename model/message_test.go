package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestContentHash_stableForIdenticalContent(t *testing.T) {
	a := &Message{Message: "hello", Title: "title", Priority: 3, Extras: []byte(`{"a":1}`)}
	b := &Message{Message: "hello", Title: "title", Priority: 3, Extras: []byte(`{"a":1}`)}
	assert.Equal(t, a.ContentHash(), b.ContentHash())
}

func TestContentHash_differsForDifferentContent(t *testing.T) {
	base := &Message{Message: "hello", Title: "title", Priority: 3, Extras: []byte(`{"a":1}`)}

	for name, other := range map[string]*Message{
		"message":  {Message: "other", Title: "title", Priority: 3, Extras: []byte(`{"a":1}`)},
		"title":    {Message: "hello", Title: "other", Priority: 3, Extras: []byte(`{"a":1}`)},
		"priority": {Message: "hello", Title: "title", Priority: 4, Extras: []byte(`{"a":1}`)},
		"extras":   {Message: "hello", Title: "title", Priority: 3, Extras: []byte(`{"a":2}`)},
	} {
		assert.NotEqual(t, base.ContentHash(), other.ContentHash(), "content hash must change with %s", name)
	}
}

func TestContentHash_absentAndEmptyExtrasAreEqual(t *testing.T) {
	withoutExtras := &Message{Message: "hello"}
	for _, empty := range [][]byte{nil, {}, []byte(`{}`), []byte(`null`), []byte(` {} `)} {
		withEmpty := &Message{Message: "hello", Extras: empty}
		assert.Equal(t, withoutExtras.ContentHash(), withEmpty.ContentHash(), "extras %q must be treated as absent", empty)
	}
}

func TestContentHash_fieldBoundaries(t *testing.T) {
	// Without length prefixes, ("ab", "c") and ("a", "bc") would collide.
	left := &Message{Message: "ab", Title: "c"}
	right := &Message{Message: "a", Title: "bc"}
	assert.NotEqual(t, left.ContentHash(), right.ContentHash())
}
