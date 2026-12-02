package feature

import (
	"encoding/binary"
	"math"
)

const audioFrameSize = 160

// pcm16ToFloat 把 little-endian 16 位 PCM 转为 [-1,1] 浮点样本。
func pcm16ToFloat(data []byte) []float32 {
	if len(data) < 2 {
		return nil
	}
	out := make([]float32, 0, len(data)/2)
	for offset := 0; offset+1 < len(data); offset += 2 {
		value := int16(binary.LittleEndian.Uint16(data[offset : offset+2]))
		out = append(out, float32(value)/32768)
	}
	return out
}

// audioVector 计算 14 维音频特征：RMS、过零率、峰值、静音比例、
// 能量通量及其波动等，最后做 L2 归一化。空输入返回全零向量。
func audioVector(samples []float32) []float32 {
	if len(samples) == 0 {
		return make([]float32, 14)
	}
	rmsValues := make([]float64, 0, len(samples)/audioFrameSize+1)
	zeroCrossings := 0
	var peak float64
	var absSum float64
	silent := 0
	for i, sample := range samples {
		value := float64(sample)
		absValue := math.Abs(value)
		absSum += absValue
		if absValue > peak {
			peak = absValue
		}
		if absValue < 0.01 {
			silent++
		}
		if i > 0 && (samples[i-1] < 0) != (sample < 0) {
			zeroCrossings++
		}
	}
	for start := 0; start < len(samples); start += audioFrameSize {
		end := start + audioFrameSize
		if end > len(samples) {
			end = len(samples)
		}
		sum := 0.0
		for _, sample := range samples[start:end] {
			value := float64(sample)
			sum += value * value
		}
		rmsValues = append(rmsValues, math.Sqrt(sum/float64(end-start)))
	}

	rmsMean, rmsStd := meanStd(rmsValues)
	zcr := float64(zeroCrossings) / float64(maxInt(1, len(samples)-1))
	silenceRatio := float64(silent) / float64(len(samples))
	meanAbs := absSum / float64(len(samples))

	flux := make([]float64, 0, maxInt(0, len(rmsValues)-1))
	active := 0
	for i, value := range rmsValues {
		if value > 0.01 {
			active++
		}
		if i > 0 {
			flux = append(flux, math.Abs(value-rmsValues[i-1]))
		}
	}
	fluxMean, fluxStd := meanStd(flux)
	activeRatio := float64(active) / float64(maxInt(1, len(rmsValues)))

	out := []float32{
		clamp01(float32(rmsMean * 4)),
		clamp01(float32(rmsStd * 8)),
		clamp01(float32(zcr)),
		clamp01(float32(peak)),
		clamp01(float32(meanAbs * 4)),
		clamp01(float32(silenceRatio)),
		clamp01(float32(fluxMean * 8)),
		clamp01(float32(fluxStd * 12)),
		clamp01(float32(activeRatio)),
		clamp01(float32(maxFloat(rmsValues) * 4)),
		clamp01(float32(minFloat(rmsValues) * 4)),
		clamp01(float32(fluxVariability(flux))),
		clamp01(float32(zcr * peak * 4)),
		clamp01(float32(activeRatio * (1 - silenceRatio))),
	}
	l2Normalize(out)
	return out
}

// fluxVariability 用能量通量的对数标准差衡量音频动态变化。
func fluxVariability(values []float64) float64 {
	if len(values) < 2 {
		return 0
	}
	_, std := meanStd(values)
	return math.Log1p(std * 100)
}

// maxFloat 返回切片最大值；空切片返回 0。
func maxFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	out := values[0]
	for _, value := range values[1:] {
		if value > out {
			out = value
		}
	}
	return out
}

// minFloat 返回切片最小值；空切片返回 0。
func minFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	out := values[0]
	for _, value := range values[1:] {
		if value < out {
			out = value
		}
	}
	return out
}

// maxInt 返回两个整数中的较大值。
func maxInt(left, right int) int {
	if left > right {
		return left
	}
	return right
}
