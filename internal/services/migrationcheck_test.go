package services

import (
	"errors"
	"testing"
	"testing/fstest"
)

// U9: the compare of the stored version with the newest file.
func TestU9_JudgeVersion(t *testing.T) {
	var pending *MigrationPendingError
	var dirty *MigrationDirtyError
	if err := judgeVersion("s", true, 4, false, 4); err != nil {
		t.Errorf("equal: %v", err)
	}
	if err := judgeVersion("s", true, 5, false, 4); err != nil {
		t.Errorf("ahead: %v", err)
	}
	if err := judgeVersion("s", true, 3, false, 4); !errors.As(err, &pending) || pending.Set != "s" {
		t.Errorf("lower: %v", err)
	}
	if err := judgeVersion("s", false, 0, false, 4); !errors.As(err, &pending) {
		t.Errorf("missing: %v", err)
	}
	if err := judgeVersion("s", true, 4, true, 4); !errors.As(err, &dirty) || dirty.Version != 4 {
		t.Errorf("dirty: %v", err)
	}
}

func TestNewestVersion(t *testing.T) {
	files := fstest.MapFS{
		"0001_a.up.sql": {}, "0001_a.down.sql": {}, "0010_b.up.sql": {}, "0010_b.down.sql": {}, "0002_c.up.sql": {}, "embed.go": {},
	}
	if got, err := newestVersion(files); err != nil || got != 10 {
		t.Fatalf("got %d, %v", got, err)
	}
}

func TestSets(t *testing.T) {
	for _, s := range migrationSets() {
		if v, err := newestVersion(s.files); err != nil || v == 0 {
			t.Errorf("%s: newest = %d, error = %v", s.table, v, err)
		}
	}
}

func TestSteps(t *testing.T) {
	var s Steps
	if s.Current() != "start" {
		t.Fatal(s.Current())
	}
	s.Set("connect")
	if s.Current() != "connect" {
		t.Fatal(s.Current())
	}
}
