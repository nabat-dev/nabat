// Copyright 2026 The Nabat Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package nabat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClassifyDisplay(t *testing.T) {
	t.Parallel()

	saveErr := errors.New("failed to save checkpoint")
	mixed := fmt.Errorf("release failed: %w", errors.Join(context.Canceled, saveErr))
	wrapped := fmt.Errorf("upload: %w", context.Canceled)
	writeErr := errors.New("write failed")

	cases := []struct {
		name    string
		fn      error
		write   error
		parent  error
		op      error
		want    error
		kind    resultKind
		samePtr bool
	}{
		{name: "success", kind: kindSuccess},
		{name: "callback failure", fn: saveErr, want: saveErr, kind: kindFailure, samePtr: true},
		{name: "mixed stays visible", fn: mixed, parent: context.Canceled, want: mixed, kind: kindFailure, samePtr: true},
		{name: "write beats cancel", fn: context.Canceled, write: writeErr, op: context.Canceled, want: writeErr, kind: kindFailure, samePtr: true},
		{name: "parent deadline", parent: context.DeadlineExceeded, want: context.DeadlineExceeded, kind: kindFailure},
		{name: "wrapped cancel during interrupt", fn: wrapped, parent: context.Canceled, want: wrapped, kind: kindCancel, samePtr: true},
		{name: "nil callback during interrupt", parent: context.Canceled, want: context.Canceled, kind: kindCancel},
		{name: "bare cancel on a healthy command", fn: context.Canceled, want: context.Canceled, kind: kindCancel},
		{name: "wrapped cancel on a healthy command", fn: wrapped, want: wrapped, kind: kindFailure, samePtr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, kind := classifyDisplay(tc.fn, tc.write, tc.parent, tc.op)
			assert.Equal(t, tc.kind, kind)
			if tc.samePtr {
				assert.Same(t, tc.want, got)
				return
			}
			assert.ErrorIs(t, got, tc.want)
		})
	}
}

func TestInspectCancelSuppressesOnlySingleCause(t *testing.T) {
	t.Parallel()

	shown := context.Canceled
	saveErr := errors.New("failed to save checkpoint")
	cases := []struct {
		name string
		err  error
		only bool
		same bool
	}{
		{name: "one wrap of the shown cancel", err: fmt.Errorf("upload: %w", shown), only: true, same: true},
		{name: "mixed failure stays visible", err: fmt.Errorf("release failed: %w", errors.Join(shown, saveErr)), only: false, same: false},
		{name: "join of cancels is not one wrap", err: errors.Join(shown, shown), only: true, same: false},
		{name: "wrapped join of cancels", err: fmt.Errorf("release: %w", errors.Join(shown, shown)), only: true, same: false},
		{name: "wrapped join with a real failure", err: fmt.Errorf("release: %w", errors.Join(shown, errors.New("save"))), only: false, same: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			only, same := inspectCancel(tc.err, shown)
			assert.Equal(t, tc.only, only)
			assert.Equal(t, tc.same, same)
		})
	}
}

type sliceCancel struct{ v any }

func (sliceCancel) Error() string { return "slice" }
func (sliceCancel) Unwrap() error { return context.Canceled }

type taggedCancel struct{ id int }

func (taggedCancel) Error() string { return "tagged" }
func (taggedCancel) Unwrap() error {
	return errors.Join(context.Canceled, context.Canceled)
}

func TestIdenticalErrorSkipsIncomparableValues(t *testing.T) {
	t.Parallel()

	shown := context.Canceled
	left := sliceCancel{v: []int{1}}
	right := sliceCancel{v: []int{1}}
	marked := taggedCancel{id: 1}
	joined := errors.Join(shown, shown)
	cases := []struct {
		name        string
		err         error
		displayed   error
		only        bool
		same        bool
		unsafeEqual bool
	}{
		{name: "slice in an interface field", err: left, displayed: right, only: true, unsafeEqual: true},
		{name: "ordinary wrap", err: fmt.Errorf("upload: %w", shown), displayed: shown, only: true, same: true},
		{name: "wrapper over a join", err: marked, displayed: marked, only: true},
		{name: "displayed join", err: joined, displayed: joined, only: true},
		{name: "wrapped join with a real failure", err: fmt.Errorf("release: %w", errors.Join(shown, errors.New("save"))), displayed: joined},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.unsafeEqual {
				assert.False(t, identicalError(tc.err, tc.displayed))
			}
			only, same := inspectCancel(tc.err, tc.displayed)
			assert.Equal(t, tc.only, only)
			assert.Equal(t, tc.same, same)
		})
	}
}

func TestLiveSinkLatchesFirstWrite(t *testing.T) {
	t.Parallel()

	writeErr := errors.New("write failed")
	cases := []struct {
		name    string
		w       io.Writer
		firstN  int
		first   error
		latched error
	}{
		{name: "failed write", w: failWriter{err: writeErr}, first: writeErr, latched: writeErr},
		{name: "short write", w: shortWriter{}, firstN: 4, latched: io.ErrShortWrite},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			canceled := false
			sink := &liveSink{w: tc.w, cancel: func() { canceled = true }}
			n, err := sink.Write([]byte("frame"))
			assert.Equal(t, tc.firstN, n)
			assert.ErrorIs(t, err, tc.first)
			assert.True(t, canceled)
			assert.ErrorIs(t, sink.Err(), tc.latched)

			n, err = sink.Write([]byte("again"))
			assert.Equal(t, 0, n)
			assert.ErrorIs(t, err, tc.latched)
		})
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return len(p) - 1, nil
}
