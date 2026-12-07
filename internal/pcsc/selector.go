package pcsc

import "strings"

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
		if strings.TrimSpace(reader.USBPath) == path {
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
