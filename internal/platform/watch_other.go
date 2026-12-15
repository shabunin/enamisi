//go:build !linux && !darwin && !windows

package platform

import "errors"

// Watch is not available on this platform: the editor notices changes made by other programs
// when it polls the open files and when the project is refreshed.
func Watch(root string, skip func(dir string) bool, notify func(paths []string)) (*Watcher, error) {
	return nil, errors.New("watching files is not supported on this platform")
}
