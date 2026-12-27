package main

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

// This file decides which account gets work. It reads no file, starts no program and gets the time from its caller, so a
// new rule costs nothing at run time and a test can try it with plain numbers.

// left is what it has left of both windows, which are full again after their reset.
func (l Login) left(now time.Time) (five, week float64) {
	five, week = l.Five, l.Week
	if !l.FiveReset.IsZero() && now.After(l.FiveReset) {
		five = 100
	}
	if !l.WeekReset.IsZero() && !now.Before(l.WeekReset) {
		week = 100
	}
	return five, week
}

// low says that no more than what the person keeps free is left of a window. Without a Keep that is nothing at all.
func (l Login) low(now time.Time) bool {
	five, week := l.left(now)
	return five <= l.Keep || week <= l.Keep
}

// room says how much of the coming work an account should get: what is left of its five hours, times what it may use of
// its week each day until the reset. So what would expire first is used first. The tasks on it share its room. What the
// person keeps free is not for this work.
func (l Login) room(running int, now time.Time) float64 {
	five, week := l.left(now)
	days := 7.0
	if now.Before(l.WeekReset) {
		days = max(0.5, l.WeekReset.Sub(now).Hours()/24)
	}
	if l.Read.IsZero() || now.Before(l.Refused) || l.low(now) {
		return 0
	}
	return (five - l.Keep) * (week - l.Keep) / days / float64(1+running)
}

// back is when an account that is signed in and has no room gets some again.
func (l Login) back(now time.Time) (at time.Time) {
	if l.Read.IsZero() {
		return at
	}
	if l.Five <= l.Keep {
		at = l.FiveReset
	}
	if l.Week <= l.Keep && l.WeekReset.After(at) {
		at = l.WeekReset
	}
	if l.Refused.After(now) && l.Refused.After(at) {
		at = l.Refused
	}
	return at
}

// byRoom puts the account that should get the next work first.
func byRoom(ls []Login, running map[string]int, now time.Time) []Login {
	ls = slices.Clone(ls)
	slices.SortStableFunc(ls, func(a, b Login) int {
		return cmp.Compare(b.room(running[b.ID], now), a.room(running[a.ID], now))
	})
	return ls
}

// rank is byRoom without the accounts that have no room.
func rank(ls []Login, running map[string]int, now time.Time) []Login {
	return slices.DeleteFunc(byRoom(ls, running, now), func(l Login) bool { return l.room(running[l.ID], now) == 0 })
}

// whole gives the accounts as if the person kept nothing.
func whole(ls []Login) []Login {
	ls = slices.Clone(ls)
	for i := range ls {
		ls[i].Keep = 0
	}
	return ls
}

const day = 24 * time.Hour

// dry says when all accounts are used up if the work goes on at the pace of this week, and when the next one has room
// again. Both are zero when they last for the coming week. It counts a percent of each account as the same amount.
func dry(ls []Login, now time.Time) (at, again time.Time) {
	ls = slices.DeleteFunc(slices.Clone(ls), func(l Login) bool { return l.Read.IsZero() })
	pace := 0.0 // percent a day
	for i := range ls {
		l := &ls[i]
		if _, l.Week = l.left(now); now.Before(l.WeekReset) {
			pace += (100 - l.Week) / max(1, 7-l.WeekReset.Sub(now).Hours()/24) // the first hours of a week say little
		} else {
			l.WeekReset = now.Add(7 * day)
		}
		l.Week = max(0, l.Week-l.Keep)
	}
	for t := now; pace > 0 && t.Before(now.Add(7*day)); t = again {
		slices.SortFunc(ls, func(a, b Login) int { return a.WeekReset.Compare(b.WeekReset) })
		again = ls[0].WeekReset
		need := pace * again.Sub(t).Hours() / 24
		for i := range ls { // what resets first goes first, as in room
			used := min(need, ls[i].Week)
			ls[i].Week, need = ls[i].Week-used, need-used
		}
		if need > 0 {
			return again.Add(-time.Duration(need / pace * float64(day))), again
		}
		ls[0].Week, ls[0].WeekReset = 100-ls[0].Keep, again.Add(7*day)
	}
	return time.Time{}, time.Time{}
}

// warning is dry in words, or nothing.
func warning(ls []Login, now time.Time) string {
	at, again := dry(ls, now)
	if at.IsZero() {
		return ""
	}
	return fmt.Sprintf("At this week's pace all accounts are used up on %s, and the next one is new on %s.",
		at.Local().Format("Mon 15:04"), again.Local().Format("Mon 15:04"))
}
