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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris || aix || zos

package nabat

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// listenTerm listens for SIGTERM only while the terminal is raw. stop removes
// it. SIGINT stays with App.Run, or with the Ctrl+C key in raw mode.
func listenTerm(onTerm func()) func() {
	if onTerm == nil || !useProcessSignals {
		return func() {}
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			signal.Stop(ch)
			close(done)
		})
	}
	go func() {
		select {
		case <-ch:
			onTerm()
		case <-done:
		}
	}()
	return stop
}
