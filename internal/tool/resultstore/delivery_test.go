package resultstore

import (
	"strings"
	"testing"
)

func TestDeliveryProtectsStructuredResultsWithinBudget(t *testing.T) {
	s := New()
	defer s.Close()
	old, _ := s.Retain("older")
	release := s.BeginDelivery()
	end := s.BeginDelivery()
	var ids []string
	for i := range 9 {
		ref, ok := s.Retain(strings.Repeat("a", 4<<20))
		if ok != (i < 4) {
			t.Fatalf("result %d retained=%v", i, ok)
		}
		if ok {
			ids = append(ids, ref)
		}
	}
	if _, _, ref := s.TrackedPreview(strings.Repeat("z", 32769)); ref != "" {
		t.Fatal("preview evicted a pending result")
	}
	end()
	if _, ok := s.Retain("late"); ok {
		t.Fatal("nested delivery released the outer batch")
	}
	if s.bytes > maxStoreBytes || s.LiveRefs()[old] {
		t.Fatal("budget or expiry")
	}
	for _, id := range ids {
		if !s.LiveRefs()[id] {
			t.Fatal("handle expired before first delivery")
		}
	}
	release()
	if _, ok := s.Retain("new"); !ok || s.LiveRefs()[ids[0]] {
		t.Fatal("normal FIFO was not restored")
	}
}

func TestCloseDuringDeliveryRevokesResults(t *testing.T) {
	s := New()
	end := s.BeginDelivery()
	ref, ok := s.Retain("fixture")
	if !ok {
		t.Fatal("missing ref")
	}
	s.Close()
	if s.LiveRefs()[ref] {
		t.Fatal("handle survived close")
	}
	end()
	if _, ok := s.Retain("fixture"); ok {
		t.Fatal("release revived closed store")
	}
}
