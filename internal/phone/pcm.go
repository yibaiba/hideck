package phone

import (
	"fmt"
	"math"

	"github.com/yibaiba/hideck/pkg/g711"
)

func DecodePCMU(payload []byte) []int16 {
	return decodePCMU(payload)
}

func EncodePCMU(pcm []int16) []byte {
	return encodePCMU(pcm)
}

func decodePCMU(payload []byte) []int16 {
	return g711.Decode(payload)
}

func encodePCMU(pcm []int16) []byte {
	return g711.Encode(pcm)
}

func resamplePCM(pcm []int16, fromRate, toRate int) ([]int16, error) {
	switch {
	case fromRate == toRate:
		return pcm, nil
	case fromRate == 8000 && toRate == 16000:
		return upsamplePCM(pcm), nil
	case fromRate == 16000 && toRate == 8000:
		if len(pcm)%2 != 0 {
			return nil, fmt.Errorf("phone: 16 kHz frame has odd sample count %d", len(pcm))
		}
		return downsamplePCM(pcm), nil
	default:
		return nil, fmt.Errorf("phone: unsupported realtime resampling %d Hz to %d Hz", fromRate, toRate)
	}
}

func upsamplePCM(pcm []int16) []int16 {
	result := make([]int16, len(pcm)*2)
	for index, sample := range pcm {
		next := sample
		if index+1 < len(pcm) {
			next = pcm[index+1]
		}
		result[index*2] = sample
		result[index*2+1] = int16((int(sample) + int(next)) / 2)
	}
	return result
}

// 81-tap Blackman-windowed sinc. At 16 kHz the 2.5 ms group delay keeps
// speech up to 3.4 kHz while rejecting frequencies above the new Nyquist limit.
const (
	lowpassTaps = 81
	cutoffHz    = 3600
)

var lowpassKernel = makeLowpassKernel()

func makeLowpassKernel() [lowpassTaps]float64 {
	var kernel [lowpassTaps]float64
	const midpoint = (lowpassTaps - 1) / 2
	const bandwidth = 2.0 * cutoffHz / wideRate
	var sum float64
	for i := range kernel {
		x := math.Pi * float64(i-midpoint)
		sinc := bandwidth
		if x != 0 {
			sinc = math.Sin(bandwidth*x) / x
		}
		phase := math.Pi * float64(i) / midpoint
		window := 0.42 - 0.5*math.Cos(phase) + 0.08*math.Cos(2*phase)
		kernel[i] = sinc * window
		sum += kernel[i]
	}
	for i := range kernel {
		kernel[i] /= sum
	}
	return kernel
}

// Each direction owns its filter history. Reuse it across packet boundaries.
type halfRateFilter struct {
	history [lowpassTaps - 1]int16
	started bool
}

func (f *halfRateFilter) process(pcm []int16) []int16 {
	if len(pcm) == 0 {
		return nil
	}
	if !f.started {
		for i := range f.history {
			f.history[i] = pcm[0]
		}
		f.started = true
	}
	data := append(f.history[:], pcm...)
	result := make([]int16, len(pcm)/2)
	for i := range result {
		window := data[2*i : 2*i+lowpassTaps]
		sum := 0.0
		for j, c := range lowpassKernel {
			sum += float64(window[j]) * c
		}
		result[i] = int16(max(math.MinInt16, min(math.MaxInt16, math.Round(sum))))
	}
	copy(f.history[:], data[len(pcm):])
	return result
}

func downsamplePCM(pcm []int16) []int16 {
	var f halfRateFilter
	return f.process(pcm)
}
