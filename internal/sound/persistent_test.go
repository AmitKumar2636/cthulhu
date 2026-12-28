// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package sound

import (
	"context"
	"testing"
	"time"
)

func TestPersistentPipelineReusedAcrossCues(t *testing.T) {
	ClosePersistentPipelines()
	defer ClosePersistentPipelines()
	before := persistentCreated.Load()

	data, err := loadSound("default", "button")
	if err != nil {
		t.Fatal(err)
	}
	player := NativePlayer{Sink: "test"}
	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := player.Play(ctx, data, 0.5, 0.25)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
	}
	if created := persistentCreated.Load() - before; created != 1 {
		t.Fatalf("created %d persistent pipelines for 5 identical-rate cues, want 1", created)
	}
}
