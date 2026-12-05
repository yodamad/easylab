package server

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithBakedImage(t *testing.T) {
	t.Parallel()

	img := BakedImage{Image: "registry.example.com/go@sha256:abc", RemoteUser: "vscode", RepoBaked: true}

	t.Run("records a bake on a lab that had none", func(t *testing.T) {
		t.Parallel()
		got := withBakedImage(nil, "go", img)
		assert.Equal(t, map[string]BakedImage{"go": img}, got)
	})

	t.Run("keeps the other templates' bakes", func(t *testing.T) {
		t.Parallel()
		other := BakedImage{Image: "registry.example.com/java:1"}
		got := withBakedImage(map[string]BakedImage{"java": other}, "go", img)
		assert.Equal(t, map[string]BakedImage{"java": other, "go": img}, got)
	})

	t.Run("replaces an earlier bake of the same template", func(t *testing.T) {
		t.Parallel()
		old := BakedImage{Image: "registry.example.com/go@sha256:old"}
		got := withBakedImage(map[string]BakedImage{"go": old}, "go", img)
		assert.Equal(t, map[string]BakedImage{"go": img}, got)
	})

	// The contract the whole fix rests on: the stored map is never written to, so
	// a reader still holding it reads a snapshot rather than racing the writer.
	t.Run("leaves its input alone", func(t *testing.T) {
		t.Parallel()
		input := map[string]BakedImage{"java": {Image: "registry.example.com/java:1"}}
		got := withBakedImage(input, "go", img)
		assert.Len(t, input, 1, "the caller's map must not gain an entry")
		assert.NotContains(t, input, "go")
		require.NotNil(t, got)
		got["another"] = img
		assert.Len(t, input, 1, "and the two must not share storage")
	})
}

func TestWithoutBakedImage(t *testing.T) {
	t.Parallel()

	java := BakedImage{Image: "registry.example.com/java:1"}

	tests := []struct {
		name   string
		images map[string]BakedImage
		remove string
		want   map[string]BakedImage
	}{
		{name: "nil stays nil", images: nil, remove: "go", want: nil},
		{name: "empty stays nil", images: map[string]BakedImage{}, remove: "go", want: nil},
		{
			// nil, not an empty map: BakedImages is omitempty, and an empty map
			// would start writing "baked_images": {} into every lab's JSON.
			name:   "removing the only bake yields nil, not an empty map",
			images: map[string]BakedImage{"go": {Image: "registry.example.com/go:1"}},
			remove: "go",
			want:   nil,
		},
		{
			name:   "keeps the other templates",
			images: map[string]BakedImage{"go": {Image: "registry.example.com/go:1"}, "java": java},
			remove: "go",
			want:   map[string]BakedImage{"java": java},
		},
		{
			name:   "removing a template that was never baked changes nothing",
			images: map[string]BakedImage{"java": java},
			remove: "go",
			want:   map[string]BakedImage{"java": java},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			before := len(tt.images)
			got := withoutBakedImage(tt.images, tt.remove)
			assert.Equal(t, tt.want, got)
			assert.Len(t, tt.images, before, "the caller's map must not be modified")
		})
	}
}

// The crash this prevents. Readers alias LabConfig.BakedImages under the job's
// RLock and then read through it after releasing the lock — RequestWorkspace
// builds a workspace spec that way, the lab page's view model does, and a lab
// portal's state does before it is encoded. A bake finishing at that moment used
// to write into that very map, and a Go map read racing a map write is a
// `concurrent map read and map write` fatal: unrecoverable, taking down every
// lab and every student session on the instance, not just the request that hit it.
//
// This reproduces that shape directly, because the production readers are a
// whole workspace request away. It is only meaningful under -race (make
// test-race), where reverting either writer to an in-place delete or assignment
// fails it.
func TestBakedImages_AnAliasedReaderNeverRacesABake(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	labID := completedLab(t, jm, WorkspaceTemplate{Name: "go"}, WorkspaceTemplate{Name: "java"})
	job, ok := jm.GetJob(labID)
	require.True(t, ok)

	const rounds = 300
	var wg sync.WaitGroup
	wg.Add(2)

	// A bake completing, then being invalidated, over and over.
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			h.updateJobConfig(labID, func(config *LabConfig) {
				config.BakedImages = withBakedImage(config.BakedImages, "go",
					BakedImage{Image: "registry.example.com/go@sha256:abc", At: time.Now()})
			})
			h.updateJobConfig(labID, func(config *LabConfig) {
				config.BakedImages = withoutBakedImage(config.BakedImages, "go")
			})
		}
	}()

	// A reader taking the map under the lock and using it after releasing it,
	// exactly as RequestWorkspace does when it resolves a template's baked image.
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			job.mu.RLock()
			var images map[string]BakedImage
			if job.Config != nil {
				images = job.Config.BakedImages
			}
			job.mu.RUnlock()

			_, _ = images["go"]
			for name := range images {
				_ = name
			}
		}
	}()

	wg.Wait()

	// And the lab is still coherent afterwards.
	job.mu.RLock()
	defer job.mu.RUnlock()
	assert.NotContains(t, job.Config.BakedImages, "go", "the last write was the invalidation")
	assert.Equal(t, []string{"go", "java"}, templateNamesOf(job.Config.WorkspaceTemplates),
		"the templates themselves are untouched")
}

func templateNamesOf(templates []WorkspaceTemplate) []string {
	names := make([]string, 0, len(templates))
	for _, t := range templates {
		names = append(names, t.Name)
	}
	return names
}
