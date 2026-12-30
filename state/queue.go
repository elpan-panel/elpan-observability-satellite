// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package state

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Queue limits (§3.4: 24 hours, the servers' figure).
const (
	QueueMaxAge     = 24 * time.Hour
	QueueMaxEntries = 2880
)

// Queue holds report bodies that could not be delivered, one file per
// round, oldest first.
type Queue struct {
	S          Store
	MaxAge     time.Duration
	MaxEntries int
}

// NewQueue makes a queue on a store with the default limits.
func NewQueue(s Store) *Queue {
	return &Queue{S: s, MaxAge: QueueMaxAge, MaxEntries: QueueMaxEntries}
}

// QueueEntry is one queued body.
type QueueEntry struct {
	Name string
	Time time.Time
}

const queueSuffix = ".otlp.json.gz"

// Push queues a body for a round at t, then drops what is too old or over
// the limit, oldest first.
func (q *Queue) Push(t time.Time, body []byte, now time.Time) error {
	name := fmt.Sprintf("%020d%s", t.UnixNano(), queueSuffix)
	if err := q.S.Write(DirQueue+"/"+name, body, ModePublic); err != nil {
		return err
	}
	_, err := q.Prune(now)
	return err
}

// Entries lists the queue, oldest first.
func (q *Queue) Entries() ([]QueueEntry, error) {
	names, err := q.S.List(DirQueue)
	if err != nil {
		return nil, err
	}
	var out []QueueEntry
	for _, n := range names {
		ts, ok := strings.CutSuffix(n, queueSuffix)
		if !ok {
			continue
		}
		ns, err := strconv.ParseInt(ts, 10, 64)
		if err != nil {
			continue
		}
		out = append(out, QueueEntry{Name: n, Time: time.Unix(0, ns)})
	}
	return out, nil
}

// Get reads a queued body.
func (q *Queue) Get(e QueueEntry) ([]byte, error) { return q.S.Read(DirQueue + "/" + e.Name) }

// Remove drops a queued body.
func (q *Queue) Remove(e QueueEntry) error { return q.S.Remove(DirQueue + "/" + e.Name) }

// Prune drops entries older than MaxAge and the oldest beyond MaxEntries,
// and returns how many it dropped.
func (q *Queue) Prune(now time.Time) (int, error) {
	es, err := q.Entries()
	if err != nil {
		return 0, err
	}
	dropped := 0
	for i, e := range es {
		if now.Sub(e.Time) > q.MaxAge || len(es)-i > q.MaxEntries {
			if err := q.Remove(e); err != nil {
				return dropped, err
			}
			dropped++
		}
	}
	return dropped, nil
}

// Len is the number of queued bodies.
func (q *Queue) Len() int {
	es, _ := q.Entries()
	return len(es)
}
