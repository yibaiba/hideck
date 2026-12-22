package simcall

import "math"

const (
	dtmfDigits = "0123456789*#"

	melodyPeriod    = 3 * sampleRate // the chime repeats every three seconds
	melodyAmplitude = 6000
	toneAmplitude   = 5000
	toneFrames      = 10 // 200 ms per digit
	toneGapFrames   = 5  // 100 ms between digits
	fadeSamples     = sampleRate / 200

	// The ringback tone an outbound call plays until it is picked up: one
	// second on, two seconds off.
	ringbackFrequency = 450
	ringbackAmplitude = 5000
	ringbackOnFrames  = 50
	ringbackPeriod    = 150
)

type note struct {
	start, length int // samples from the start of the period
	frequency     float64
}

// A rising three-note chime: easy to recognise, and silent most of the period
// so the echo of the listener's own voice stays audible.
var melody = []note{
	{start: 0, length: sampleRate * 18 / 100, frequency: 523.25},
	{start: sampleRate / 4, length: sampleRate * 18 / 100, frequency: 659.25},
	{start: sampleRate / 2, length: sampleRate * 30 / 100, frequency: 783.99},
}

// program generates what the simulated far end says: the chime, and the DTMF
// tone of every digit it received so the sender hears the key press arrive.
type program struct {
	sample   int
	toneLow  float64
	toneHigh float64
	toneLeft int // frames of the current tone
	gapLeft  int // frames of silence after it
	toneAt   int // samples into the current tone
}

func newProgram() *program { return &program{} }

func (p *program) playingTone() bool { return p.toneLeft > 0 || p.gapLeft > 0 }

func (p *program) startTone(digit byte) {
	low, high, ok := dtmfFrequencies(digit)
	if !ok {
		return
	}
	p.toneLow, p.toneHigh, p.toneLeft, p.gapLeft, p.toneAt = low, high, toneFrames, toneGapFrames, 0
}

func (p *program) next() []int16 {
	frame := make([]int16, frameSamples)
	switch {
	case p.toneLeft > 0:
		total := toneFrames * frameSamples
		for index := range frame {
			at := float64(p.toneAt) / sampleRate
			value := math.Sin(2*math.Pi*p.toneLow*at) + math.Sin(2*math.Pi*p.toneHigh*at)
			frame[index] = int16(toneAmplitude * value * envelope(p.toneAt, total))
			p.toneAt++
		}
		p.toneLeft--
	case p.gapLeft > 0:
		p.gapLeft--
	default:
		for index := range frame {
			frame[index] = melodySample(p.sample + index)
		}
	}
	p.sample += frameSamples
	return frame
}

func melodySample(sample int) int16 {
	position := sample % melodyPeriod
	for _, current := range melody {
		offset := position - current.start
		if offset < 0 || offset >= current.length {
			continue
		}
		value := math.Sin(2 * math.Pi * current.frequency * float64(offset) / sampleRate)
		return int16(melodyAmplitude * value * envelope(offset, current.length))
	}
	return 0
}

// ringbackFrame is the ringback tone at the given 20 ms tick since dialing.
func ringbackFrame(tick int) []int16 {
	frame := make([]int16, frameSamples)
	position := tick % ringbackPeriod
	if position >= ringbackOnFrames {
		return frame
	}
	total := ringbackOnFrames * frameSamples
	for index := range frame {
		at := position*frameSamples + index
		value := math.Sin(2 * math.Pi * ringbackFrequency * float64(at) / sampleRate)
		frame[index] = int16(ringbackAmplitude * value * envelope(at, total))
	}
	return frame
}

// envelope fades the first and last few milliseconds so tones do not click.
func envelope(position, length int) float64 {
	edge := min(position, length-1-position)
	if edge >= fadeSamples {
		return 1
	}
	return float64(max(edge, 0)) / fadeSamples
}

func dtmfFrequencies(digit byte) (low, high float64, ok bool) {
	rows := [4]float64{697, 770, 852, 941}
	columns := [3]float64{1209, 1336, 1477}
	layout := [4]string{"123", "456", "789", "*0#"}
	for row, keys := range layout {
		for column := range len(keys) {
			if keys[column] == digit {
				return rows[row], columns[column], true
			}
		}
	}
	return 0, 0, false
}
