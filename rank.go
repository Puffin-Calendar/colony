package main

import (
	"cmp"
	"slices"
	"time"
)

// This file decides which account gets work. It reads no file, starts no program and gets the time from its caller, so a
// new rule costs nothing at run time and a test can try it with plain numbers.

// keep is the percent of each window that tasks leave free for the person. A chat of the person may use it.
const keep = 10

// room says how much of the coming work an account should get: what is left of its five hours, times what it may use of
// its week each day until the reset. So what would expire first is used first. The tasks on it share its room. The
// percent in spare are not for this work.
func (l Login) room(running int, now time.Time, spare float64) float64 {
	five, week := l.Five, l.Week
	if !l.FiveReset.IsZero() && now.After(l.FiveReset) {
		five = 100
	}
	days := 7.0
	if now.Before(l.WeekReset) {
		days = max(0.5, l.WeekReset.Sub(now).Hours()/24)
	} else if !l.WeekReset.IsZero() {
		week = 100
	}
	if l.Read.IsZero() || now.Before(l.Refused) || five <= spare || week <= spare {
		return 0
	}
	return (five - spare) * (week - spare) / days / float64(1+running)
}

// back is when an account that is signed in and has no room gets some again.
func (l Login) back(now time.Time) (at time.Time) {
	if l.Read.IsZero() {
		return at
	}
	if l.Five <= keep {
		at = l.FiveReset
	}
	if l.Week <= keep && l.WeekReset.After(at) {
		at = l.WeekReset
	}
	if l.Refused.After(now) && l.Refused.After(at) {
		at = l.Refused
	}
	return at
}

// byRoom puts the account that should get the next work first.
func byRoom(ls []Login, running map[string]int, now time.Time, spare float64) []Login {
	ls = slices.Clone(ls)
	slices.SortStableFunc(ls, func(a, b Login) int {
		return cmp.Compare(b.room(running[b.ID], now, spare), a.room(running[a.ID], now, spare))
	})
	return ls
}

// rank is byRoom without the accounts that have no room.
func rank(ls []Login, running map[string]int, now time.Time, spare float64) []Login {
	return slices.DeleteFunc(byRoom(ls, running, now, spare), func(l Login) bool { return l.room(running[l.ID], now, spare) == 0 })
}

// forChat ranks the accounts for a chat of the person, who gets what tasks leave free when nothing else is left.
func forChat(ls []Login, running map[string]int, now time.Time) []Login {
	if out := rank(ls, running, now, keep); len(out) > 0 {
		return out
	}
	return rank(ls, running, now, 0)
}
