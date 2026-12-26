package main

import "testing"

func TestPositionOrder(t *testing.T) {
	if !(Position{5, 10}).AtLeast(Position{4, 999}) {
		t.Error("a newer epoch must beat a longer log")
	}
	if (Position{4, 999}).AtLeast(Position{5, 10}) {
		t.Error("an older epoch must never win")
	}
	if !(Position{4, 10}).AtLeast(Position{4, 10}) {
		t.Error("equal logs may elect each other")
	}
}

func TestStatePosition(t *testing.T) {
	s := State{Base: 3, Follow: 7, FollowSwitch: 100}
	if got := s.Position(99); got != (Position{3, 99}) {
		t.Errorf("must not claim the new epoch before reaching its start: %v", got)
	}
	if got := s.Position(100); got != (Position{7, 100}) {
		t.Errorf("got %v", got)
	}
	// After a rewind there is no base claim until the leader's start is reached.
	if got := (State{Follow: 7, FollowSwitch: 100}).Position(50); got.Epoch != 0 {
		t.Errorf("a half-recovered member must not vote: %v", got)
	}
	if got := (State{Base: 3, Cap: 40}).Position(60); got != (Position{3, 40}) {
		t.Errorf("WAL from an unrecorded promotion must not count: %v", got)
	}
	if got := (State{Base: 3, Dirty: true}).Position(60); got.Epoch != 0 {
		t.Errorf("a dirty member must not vote: %v", got)
	}
}

func TestIsPrefix(t *testing.T) {
	// 1 -> 5 (at 100) -> 9 (at 200), and a dead branch 1 -> 7 (at 120).
	h := map[int64]Epoch{
		1: {}, 5: {Parent: 1, Fork: 100}, 9: {Parent: 5, Fork: 200}, 7: {Parent: 1, Fork: 120},
	}
	for _, c := range []struct {
		pos  Position
		want bool
	}{
		{Position{1, 100}, true}, {Position{1, 101}, false},
		{Position{5, 200}, true}, {Position{5, 201}, false},
		{Position{9, 999}, true}, {Position{7, 120}, false},
		{Position{0, 0}, false}, {Position{42, 1}, false},
	} {
		if got := IsPrefix(c.pos, 9, h); got != c.want {
			t.Errorf("IsPrefix(%v) = %v, want %v", c.pos, got, c.want)
		}
	}
}
