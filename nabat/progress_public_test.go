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

package nabat_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"

	"nabat.dev/nabat"
)

func TestProgressPublicSurface(t *testing.T) {
	t.Parallel()

	// The parameter types are the contract. A two-argument Progress callback,
	// an any dispatcher, or different counter and question signatures will
	// not compile. Counting stays on ProgressCounter.
	acceptProgressAPI(
		(*nabat.ProgressCounter).Increment,
		(*nabat.ProgressCounter).Add,
		(*nabat.ProgressCounter).Set,
		(*nabat.Context).Progress,
		(*nabat.Context).ProgressEach[string],
		(*nabat.Progress).Interact,
		(*nabat.Progress).InteractAs[string],
	)

	for _, tc := range []struct{ name string }{
		{name: "Increment"},
		{name: "Add"},
		{name: "Set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, ok := reflect.TypeFor[nabat.Progress]().MethodByName(tc.name)
			assert.Falsef(t, ok, "Progress.%s must not exist", tc.name)
			_, ok = reflect.TypeFor[*nabat.Progress]().MethodByName(tc.name)
			assert.Falsef(t, ok, "*Progress.%s must not exist", tc.name)
		})
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[nabat.Progress](), reflect.TypeFor[nabat.ProgressCounter]()} {
		for field := range typ.Fields() {
			assert.Falsef(t, field.IsExported(), "%s.%s must stay unexported", typ.Name(), field.Name)
		}
	}
}

func acceptProgressAPI(
	_ func(*nabat.ProgressCounter),
	_ func(*nabat.ProgressCounter, int),
	_ func(*nabat.ProgressCounter, int),
	_ func(*nabat.Context, int, func(context.Context, *nabat.Progress, *nabat.ProgressCounter) error, ...nabat.ProgressOption) error,
	_ func(*nabat.Context, []string, func(context.Context, *nabat.Progress, string) error, ...nabat.ProgressOption) error,
	_ func(*nabat.Progress, context.Context, func(*nabat.Context) error) error,
	_ func(*nabat.Progress, context.Context, func(*nabat.Context) (string, error)) (string, error),
) {
}
