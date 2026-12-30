package pcsc

import (
	"fmt"
	"strings"
)

func (selector Selector) UsesUSBPath() bool {
	path := strings.TrimSpace(selector.USBPath)
	return path != "" && !strings.HasPrefix(path, "pcsc:")
}

func (selector Selector) readerName() string {
	if name := strings.TrimSpace(selector.ReaderName); name != "" {
		return name
	}
	path := strings.TrimSpace(selector.USBPath)
	if strings.HasPrefix(path, "pcsc:") {
		return strings.TrimSpace(strings.TrimPrefix(path, "pcsc:"))
	}
	return ""
}

func (reader Reader) Selector() Selector {
	return Selector{USBPath: strings.TrimSpace(reader.USBPath), ReaderName: strings.TrimSpace(reader.Name)}
}

// PreferredSelector keeps the physical port across the backend's second scan.
// The original sysfs name can already refer to another controller by then.
func (reader Reader) PreferredSelector() Selector {
	selector := reader.Selector()
	if stable := strings.TrimSpace(reader.StableUSBPath); stable != "" {
		selector.USBPath = stable
	}
	return selector
}

// MatchesUSBPath accepts the current sysfs name and the stable path, both only as
// a whole: a matching port number alone may be another controller's reader.
func (reader Reader) MatchesUSBPath(path string) bool {
	path = strings.TrimSpace(path)
	return path != "" && (path == strings.TrimSpace(reader.USBPath) || path == reader.StableUSBPath)
}

// NotFoundError reports the binding and what was actually connected, so a
// renumbered bus, an unreadable USB path and an absent reader can be told apart.
func NotFoundError(readers []Reader, selector Selector) error {
	found := make([]string, 0, len(readers))
	for _, reader := range readers {
		entry := fmt.Sprintf("{name=%q usb_path=%q stable_usb_path=%q", reader.Name, reader.USBPath, reader.StableUSBPath)
		if reader.PathError != "" {
			entry += fmt.Sprintf(" path_error=%q", reader.PathError)
		}
		found = append(found, entry+"}")
	}
	return fmt.Errorf("%w: pcsc_usb_path=%q pcsc_reader_name=%q connected=[%s]",
		ErrReaderNotFound, selector.USBPath, selector.ReaderName, strings.Join(found, " "))
}

// ConflictsWith compares configured identities without turning a USB binding's
// stale display name into a claim on another port. Live aliases are resolved at
// worker registration, where the complete reader list is available.
func (selector Selector) ConflictsWith(other Selector) bool {
	if selector.UsesUSBPath() || other.UsesUSBPath() {
		if !selector.UsesUSBPath() || !other.UsesUSBPath() || strings.TrimSpace(selector.USBPath) != strings.TrimSpace(other.USBPath) {
			return false
		}
		left, right := selector.readerName(), other.readerName()
		return left == "" || right == "" || left == right
	}
	name := selector.readerName()
	return name != "" && name == other.readerName()
}

func MatchReader(readers []Reader, selector Selector) (Reader, bool) {
	if !selector.UsesUSBPath() {
		return uniqueNamedReader(readers, selector.readerName())
	}
	path := strings.TrimSpace(selector.USBPath)
	candidates := make([]Reader, 0, 1)
	for _, reader := range readers {
		if reader.MatchesUSBPath(path) {
			candidates = append(candidates, reader)
		}
	}
	if len(candidates) == 1 {
		return candidates[0], true
	}
	return uniqueNamedReader(candidates, strings.TrimSpace(selector.ReaderName))
}

func uniqueNamedReader(readers []Reader, name string) (Reader, bool) {
	var matched Reader
	count := 0
	if name == "" {
		return matched, false
	}
	for _, reader := range readers {
		if strings.TrimSpace(reader.Name) == name {
			matched = reader
			count++
		}
	}
	return matched, count == 1
}
