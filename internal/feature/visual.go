package feature

import (
	"math"
	"sort"
)

const (
	hueBins      = 12
	gridSize     = 3
	edgeBins     = 8
	textureBins  = 8
	phashSize    = 32
	phashLowSize = 8
)

type rgbFrame struct {
	Width  int
	Height int
	Pixels []byte
}

// aggregateFrames 汇总采样帧：平均视觉向量、逐帧 pHash 与帧间差异统计。
func aggregateFrames(frames []rgbFrame) ([]float32, []uint64, []float32) {
	if len(frames) == 0 {
		return nil, nil, nil
	}
	first := frameVector(frames[0])
	if len(first) == 0 {
		return nil, nil, nil
	}
	sum := make([]float32, len(first))
	hashes := make([]uint64, 0, len(frames))
	for _, frame := range frames {
		vector := frameVector(frame)
		for index := range sum {
			sum[index] += vector[index]
		}
		hashes = append(hashes, perceptualHash(frame))
	}
	for index := range sum {
		sum[index] /= float32(len(frames))
	}
	l2Normalize(sum)

	diffMean, diffStd := 0.0, 0.0
	if len(frames) > 1 {
		diffs := make([]float64, 0, len(frames)-1)
		for i := 1; i < len(frames); i++ {
			diffs = append(diffs, frameDifference(frames[i-1], frames[i]))
		}
		diffMean, diffStd = meanStd(diffs)
	}
	return sum, hashes, []float32{clamp01(float32(diffMean)), clamp01(float32(diffStd * 4))}
}

// frameVector 组合色相、九宫格颜色、边缘、纹理与色彩统计，得到单帧视觉向量。
func frameVector(frame rgbFrame) []float32 {
	gray := grayscale(frame)
	if len(gray) == 0 {
		return nil
	}

	hue := hueHistogram(frame)
	grid := gridColors(frame)
	edge := edgeFeatures(gray, frame.Width, frame.Height)
	texture := textureFeatures(gray, frame.Width, frame.Height)
	stats := colorStats(frame, gray)

	groups := []struct {
		weight float32
		values []float32
	}{
		{0.22, hue},
		{0.28, grid},
		{0.20, edge},
		{0.15, texture},
		{0.15, stats},
	}
	var out []float32
	for _, group := range groups {
		values := append([]float32(nil), group.values...)
		l2Normalize(values)
		for _, value := range values {
			out = append(out, value*group.weight)
		}
	}
	l2Normalize(out)
	return out
}

// grayscale 按 BT.601 权重把 RGB24 转为 [0,1] 灰度。
func grayscale(frame rgbFrame) []float32 {
	if frame.Width <= 0 || frame.Height <= 0 || len(frame.Pixels) < frame.Width*frame.Height*3 {
		return nil
	}
	out := make([]float32, frame.Width*frame.Height)
	for i := 0; i < len(out); i++ {
		offset := i * 3
		out[i] = (0.299*float32(frame.Pixels[offset]) +
			0.587*float32(frame.Pixels[offset+1]) +
			0.114*float32(frame.Pixels[offset+2])) / 255
	}
	return out
}

// hueHistogram 统计 12 档饱和度加权色相直方图，并忽略接近黑白的像素。
func hueHistogram(frame rgbFrame) []float32 {
	out := make([]float32, hueBins)
	total := float32(0)
	for offset := 0; offset+2 < len(frame.Pixels); offset += 3 {
		r := float32(frame.Pixels[offset]) / 255
		g := float32(frame.Pixels[offset+1]) / 255
		b := float32(frame.Pixels[offset+2]) / 255
		hue, saturation, value := rgbToHSV(r, g, b)
		if saturation < 0.10 || value < 0.05 {
			continue
		}
		bin := int(hue * hueBins)
		if bin >= hueBins {
			bin = hueBins - 1
		}
		weight := saturation * value
		out[bin] += weight
		total += weight
	}
	if total > 0 {
		for i := range out {
			out[i] /= total
		}
	}
	return out
}

// rgbToHSV 把 [0,1] RGB 转换为色相、饱和度与明度。
func rgbToHSV(r, g, b float32) (float32, float32, float32) {
	maxValue := max32(r, max32(g, b))
	minValue := min32(r, min32(g, b))
	delta := maxValue - minValue
	value := maxValue
	if maxValue <= 0 {
		return 0, 0, 0
	}
	saturation := delta / maxValue
	if delta <= 0 {
		return 0, saturation, value
	}
	var hue float32
	switch maxValue {
	case r:
		hue = (g - b) / delta
		if g < b {
			hue += 6
		}
	case g:
		hue = (b-r)/delta + 2
	default:
		hue = (r-g)/delta + 4
	}
	hue /= 6
	return hue, saturation, value
}

// gridColors 计算 3x3 网格的平均 RGB，保留空间色彩布局。
func gridColors(frame rgbFrame) []float32 {
	out := make([]float32, gridSize*gridSize*3)
	for cellY := 0; cellY < gridSize; cellY++ {
		startY := cellY * frame.Height / gridSize
		endY := (cellY + 1) * frame.Height / gridSize
		for cellX := 0; cellX < gridSize; cellX++ {
			startX := cellX * frame.Width / gridSize
			endX := (cellX + 1) * frame.Width / gridSize
			var sumR, sumG, sumB float32
			count := 0
			for y := startY; y < endY; y++ {
				for x := startX; x < endX; x++ {
					offset := (y*frame.Width + x) * 3
					sumR += float32(frame.Pixels[offset])
					sumG += float32(frame.Pixels[offset+1])
					sumB += float32(frame.Pixels[offset+2])
					count++
				}
			}
			base := (cellY*gridSize + cellX) * 3
			if count > 0 {
				out[base] = sumR / float32(count) / 255
				out[base+1] = sumG / float32(count) / 255
				out[base+2] = sumB / float32(count) / 255
			}
		}
	}
	return out
}

// edgeFeatures 用 Sobel 梯度统计 8 档方向直方图与边缘密度。
func edgeFeatures(gray []float32, width, height int) []float32 {
	hist := make([]float32, edgeBins)
	var magnitudeSum float32
	count := 0
	for y := 1; y < height-1; y++ {
		for x := 1; x < width-1; x++ {
			gx := sobelX(gray, width, x, y)
			gy := sobelY(gray, width, x, y)
			magnitude := float32(math.Hypot(float64(gx), float64(gy)))
			if magnitude <= 0.01 {
				continue
			}
			angle := float32(math.Atan2(float64(gy), float64(gx)))
			if angle < 0 {
				angle += 2 * math.Pi
			}
			bin := int(angle / (2 * math.Pi) * edgeBins)
			if bin >= edgeBins {
				bin = edgeBins - 1
			}
			hist[bin] += magnitude
			magnitudeSum += magnitude
			count++
		}
	}
	if magnitudeSum > 0 {
		for i := range hist {
			hist[i] /= magnitudeSum
		}
	}
	density := float32(0)
	if count > 0 {
		density = clamp01(magnitudeSum / float32(count) / 4)
	}
	return append(hist, density)
}

// textureFeatures 统计梯度幅度直方图与拉普拉斯方差，衡量画面纹理强度。
func textureFeatures(gray []float32, width, height int) []float32 {
	hist := make([]float32, textureBins)
	var total float32
	lapValues := make([]float64, 0, (width-2)*(height-2))
	for y := 1; y < height-1; y++ {
		for x := 1; x < width-1; x++ {
			gx := sobelX(gray, width, x, y)
			gy := sobelY(gray, width, x, y)
			magnitude := float32(math.Hypot(float64(gx), float64(gy)))
			bin := int(magnitude / 0.5)
			if bin >= textureBins {
				bin = textureBins - 1
			}
			hist[bin] += magnitude
			total += magnitude

			center := gray[y*width+x]
			lap := 4*center -
				gray[(y-1)*width+x] -
				gray[(y+1)*width+x] -
				gray[y*width+x-1] -
				gray[y*width+x+1]
			lapValues = append(lapValues, float64(lap))
		}
	}
	if total > 0 {
		for i := range hist {
			hist[i] /= total
		}
	}
	variance := 0.0
	if len(lapValues) > 0 {
		_, variance = meanStd(lapValues)
	}
	lap := clamp01(float32(math.Log1p(variance) / math.Log1p(4)))
	return append(hist, lap)
}

// colorStats 返回亮度、对比度、色彩丰富度与平均饱和度。
func colorStats(frame rgbFrame, gray []float32) []float32 {
	var sum, sumSquares float32
	for _, value := range gray {
		sum += value
		sumSquares += value * value
	}
	brightness := sum / float32(len(gray))
	contrast := float32(math.Sqrt(float64(max32(0, sumSquares/float32(len(gray))-brightness*brightness))))

	var sumSaturation float32
	var rgSum, gbSum, rbSum float32
	var rgSquares, gbSquares, rbSquares float32
	pixels := len(frame.Pixels) / 3
	for offset := 0; offset+2 < len(frame.Pixels); offset += 3 {
		r := float32(frame.Pixels[offset]) / 255
		g := float32(frame.Pixels[offset+1]) / 255
		b := float32(frame.Pixels[offset+2]) / 255
		_, saturation, _ := rgbToHSV(r, g, b)
		sumSaturation += saturation
		rg := r - g
		gb := g - b
		rb := r - b
		rgSum += rg
		gbSum += gb
		rbSum += rb
		rgSquares += rg * rg
		gbSquares += gb * gb
		rbSquares += rb * rb
	}
	if pixels > 0 {
		sumSaturation /= float32(pixels)
	}
	colorfulness := float32(0)
	if pixels > 0 {
		n := float32(pixels)
		rgVar := rgSquares/n - (rgSum/n)*(rgSum/n)
		gbVar := gbSquares/n - (gbSum/n)*(gbSum/n)
		rbVar := rbSquares/n - (rbSum/n)*(rbSum/n)
		colorfulness = clamp01(float32(math.Sqrt(float64(max32(0, rgVar) + max32(0, gbVar) + max32(0, rbVar)))))
	}
	return []float32{
		clamp01(brightness),
		clamp01(contrast * 2),
		colorfulness,
		clamp01(sumSaturation),
	}
}

// sobelX 返回 (x,y) 处的水平 Sobel 梯度。
func sobelX(gray []float32, width, x, y int) float32 {
	return -gray[(y-1)*width+x-1] + gray[(y-1)*width+x+1] -
		2*gray[y*width+x-1] + 2*gray[y*width+x+1] -
		gray[(y+1)*width+x-1] + gray[(y+1)*width+x+1]
}

// sobelY 返回 (x,y) 处的垂直 Sobel 梯度。
func sobelY(gray []float32, width, x, y int) float32 {
	return -gray[(y-1)*width+x-1] - 2*gray[(y-1)*width+x] - gray[(y-1)*width+x+1] +
		gray[(y+1)*width+x-1] + 2*gray[(y+1)*width+x] + gray[(y+1)*width+x+1]
}

// perceptualHash 对 32x32 灰度图做 2D DCT，取低频 8x8 系数中位数生成 64 位 pHash。
//
// 纯色或方差过低的帧无法形成稳定指纹，返回 0 表示忽略。
func perceptualHash(frame rgbFrame) uint64 {
	small := resizeGray(frame, phashSize, phashSize)
	if len(small) != phashSize*phashSize {
		return 0
	}
	grayValues := make([]float64, len(small))
	for i, value := range small {
		grayValues[i] = float64(value)
	}
	_, variance := meanStd(grayValues)
	if variance < 1e-8 {
		return 0
	}
	coefficients := make([]float64, phashSize*phashSize)
	for y := 0; y < phashSize; y++ {
		for x := 0; x < phashSize; x++ {
			coefficients[y*phashSize+x] = float64(small[y*phashSize+x])
		}
	}
	dct2D(coefficients, phashSize)

	lowValues := make([]float64, 0, phashLowSize*phashLowSize-1)
	for y := 0; y < phashLowSize; y++ {
		for x := 0; x < phashLowSize; x++ {
			if x == 0 && y == 0 {
				continue
			}
			lowValues = append(lowValues, coefficients[y*phashSize+x])
		}
	}
	median := medianFloat(lowValues)
	var hash uint64
	bit := 0
	for _, value := range lowValues {
		if value > median {
			hash |= 1 << bit
		}
		bit++
	}
	return hash
}

// dct2D 对方阵原地执行二维离散余弦变换。
func dct2D(values []float64, size int) {
	rows := make([]float64, size)
	for y := 0; y < size; y++ {
		copy(rows, values[y*size:(y+1)*size])
		dct1D(rows)
		copy(values[y*size:(y+1)*size], rows)
	}
	columns := make([]float64, size)
	for x := 0; x < size; x++ {
		for y := 0; y < size; y++ {
			columns[y] = values[y*size+x]
		}
		dct1D(columns)
		for y := 0; y < size; y++ {
			values[y*size+x] = columns[y]
		}
	}
}

// dct1D 对一维序列原地执行 DCT-II。
func dct1D(values []float64) {
	size := len(values)
	out := make([]float64, size)
	for u := 0; u < size; u++ {
		sum := 0.0
		for x := 0; x < size; x++ {
			sum += values[x] * math.Cos(float64((2*x+1)*u)*math.Pi/float64(2*size))
		}
		scale := math.Sqrt(2 / float64(size))
		if u == 0 {
			scale = math.Sqrt(1 / float64(size))
		}
		out[u] = sum * scale
	}
	copy(values, out)
}

// resizeGray 用区域平均把 RGB 帧缩放为指定尺寸的灰度图。
func resizeGray(frame rgbFrame, width, height int) []float32 {
	if frame.Width <= 0 || frame.Height <= 0 {
		return nil
	}
	out := make([]float32, width*height)
	for y := 0; y < height; y++ {
		y0 := y * frame.Height / height
		y1 := (y + 1) * frame.Height / height
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < width; x++ {
			x0 := x * frame.Width / width
			x1 := (x + 1) * frame.Width / width
			if x1 <= x0 {
				x1 = x0 + 1
			}
			sum := 0.0
			count := 0
			for yy := y0; yy < y1; yy++ {
				for xx := x0; xx < x1; xx++ {
					offset := (yy*frame.Width + xx) * 3
					sum += 0.299*float64(frame.Pixels[offset]) +
						0.587*float64(frame.Pixels[offset+1]) +
						0.114*float64(frame.Pixels[offset+2])
					count++
				}
			}
			if count > 0 {
				out[y*width+x] = float32(sum / float64(count) / 255)
			}
		}
	}
	return out
}

// frameDifference 返回两帧缩放灰度图的平均绝对差。
func frameDifference(left, right rgbFrame) float64 {
	a := resizeGray(left, 32, 32)
	b := resizeGray(right, 32, 32)
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	sum := 0.0
	for i := range a {
		sum += math.Abs(float64(a[i] - b[i]))
	}
	return sum / float64(len(a))
}

// rhythmVector 组合关键帧频率、关键帧间隔与帧间差异，形成 5 维节奏向量。
func rhythmVector(info mediaInfo, diffs []float32) []float32 {
	durationMinutes := float64(info.DurationMS) / 60_000
	if durationMinutes <= 0 {
		durationMinutes = 1
	}
	keyframeRate := float64(len(info.KeyframeMS)) / durationMinutes
	intervals := make([]float64, 0, maxInt(0, len(info.KeyframeMS)-1))
	for i := 1; i < len(info.KeyframeMS); i++ {
		intervals = append(intervals, float64(info.KeyframeMS[i]-info.KeyframeMS[i-1])/1000)
	}
	meanInterval, stdInterval := meanStd(intervals)
	diffMean, diffStd := 0.0, 0.0
	if len(diffs) >= 2 {
		diffMean = float64(diffs[0])
		diffStd = float64(diffs[1])
	}
	out := []float32{
		clamp01(float32(keyframeRate / 20)),
		clamp01(float32(meanInterval / 10)),
		clamp01(float32(stdInterval / 10)),
		clamp01(float32(diffMean)),
		clamp01(float32(diffStd)),
	}
	l2Normalize(out)
	return out
}

// meanStd 返回均值与总体标准差；空输入返回 0,0。
func meanStd(values []float64) (float64, float64) {
	if len(values) == 0 {
		return 0, 0
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	mean := sum / float64(len(values))
	variance := 0.0
	for _, value := range values {
		delta := value - mean
		variance += delta * delta
	}
	variance /= float64(len(values))
	return mean, math.Sqrt(variance)
}

// medianFloat 返回中位数，不修改输入切片。
func medianFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	copyValues := append([]float64(nil), values...)
	sort.Float64s(copyValues)
	middle := len(copyValues) / 2
	if len(copyValues)%2 == 0 {
		return (copyValues[middle-1] + copyValues[middle]) / 2
	}
	return copyValues[middle]
}

// l2Normalize 原地把向量缩放到单位长度；全零向量保持不变。
func l2Normalize(values []float32) {
	sum := float64(0)
	for _, value := range values {
		sum += float64(value * value)
	}
	if sum <= 0 {
		return
	}
	scale := float32(1 / math.Sqrt(sum))
	for i := range values {
		values[i] *= scale
	}
}

// clamp01 把数值截断到 [0,1]。
func clamp01(value float32) float32 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

// max32 返回两个 float32 中的较大值。
func max32(left, right float32) float32 {
	if left > right {
		return left
	}
	return right
}

// min32 返回两个 float32 中的较小值。
func min32(left, right float32) float32 {
	if left < right {
		return left
	}
	return right
}
