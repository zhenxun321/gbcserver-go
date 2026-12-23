package imageutil

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
)

// Options 控制上传和历史资源压缩的尺寸与 JPEG 质量。
type Options struct {
	MaxDimension  int
	JPEGQuality   int
	ForceReencode bool
}

// Compress 将可解码的 PNG/JPEG 图片缩放并重新编码；WebP 和 GIF 原样保留，避免改变动画或引入额外编解码器。
// 当图片超出 MaxDimension 或设置了 ForceReencode 时始终返回缩放/重编码后的结果；
// 否则仅在压缩结果更小时返回新数据，调用方可以直接安全覆盖原文件。
func Compress(data []byte, extension string, options Options) ([]byte, bool, error) {
	if len(data) == 0 {
		return nil, false, errors.New("图片为空")
	}
	extension = strings.ToLower(strings.TrimSpace(extension))
	if extension == ".webp" || extension == ".gif" {
		return data, false, nil
	}
	if extension != ".png" && extension != ".jpg" && extension != ".jpeg" {
		return nil, false, errors.New("不支持的图片格式")
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, false, err
	}
	if config.Width < 1 || config.Height < 1 || int64(config.Width)*int64(config.Height) > 16*1024*1024 {
		return nil, false, errors.New("图片分辨率过高")
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false, err
	}
	bounds := decoded.Bounds()
	limit := options.MaxDimension
	needsResize := limit > 0 && (bounds.Dx() > limit || bounds.Dy() > limit)

	var output bytes.Buffer
	resized := resizeNearest(decoded, limit)
	switch extension {
	case ".jpg", ".jpeg":
		quality := options.JPEGQuality
		if quality < 1 || quality > 100 {
			quality = 82
		}
		if err := jpeg.Encode(&output, resized, &jpeg.Options{Quality: quality}); err != nil {
			return nil, false, err
		}
	case ".png":
		encoder := png.Encoder{CompressionLevel: png.BestCompression}
		if err := encoder.Encode(&output, resized); err != nil {
			return nil, false, err
		}
	}
	if output.Len() > 0 && (needsResize || options.ForceReencode || output.Len() < len(data)) {
		return output.Bytes(), true, nil
	}
	return data, false, nil
}

// DecodeDimensions 读取图片尺寸，用于命令输出和压缩统计。
func DecodeDimensions(data []byte) (width, height int, err error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, err
	}
	return config.Width, config.Height, nil
}

func resizeNearest(src image.Image, maxDimension int) image.Image {
	if maxDimension <= 0 {
		return src
	}
	bounds := src.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= maxDimension && height <= maxDimension {
		return src
	}
	scale := float64(maxDimension) / float64(width)
	if height > width {
		scale = float64(maxDimension) / float64(height)
	}
	newWidth := max(1, int(float64(width)*scale+0.5))
	newHeight := max(1, int(float64(height)*scale+0.5))
	result := image.NewNRGBA(image.Rect(0, 0, newWidth, newHeight))

	// 预计算 X 轴采样索引与 8-bit 定点权重（0..256），避免内层循环重复浮点运算。
	xLeft := make([]int, newWidth)
	xRight := make([]int, newWidth)
	xWeight := make([]uint32, newWidth)
	scaleX := float64(width) / float64(newWidth)
	maxX := float64(width - 1)
	for x := 0; x < newWidth; x++ {
		sourceX := clampFloat((float64(x)+0.5)*scaleX-0.5, 0, maxX)
		left := int(math.Floor(sourceX))
		right := min(left+1, width-1)
		xLeft[x] = left
		xRight[x] = right
		xWeight[x] = uint32(math.Round((sourceX - float64(left)) * 256))
	}

	scaleY := float64(height) / float64(newHeight)
	maxY := float64(height - 1)

	switch img := src.(type) {
	case *image.NRGBA:
		resizeNRGBAFast(img, result, bounds, height, newWidth, newHeight, scaleY, maxY, xLeft, xRight, xWeight)
		return result
	case *image.RGBA:
		resizeRGBAFast(img, result, bounds, height, newWidth, newHeight, scaleY, maxY, xLeft, xRight, xWeight)
		return result
	case *image.YCbCr:
		resizeYCbCrFast(img, result, bounds, height, newWidth, newHeight, scaleY, maxY, xLeft, xRight, xWeight)
		return result
	}

	// 通用回退路径（调色板/灰度等少见色彩模型）
	for y := 0; y < newHeight; y++ {
		sourceY := clampFloat((float64(y)+0.5)*scaleY-0.5, 0, maxY)
		top := int(math.Floor(sourceY))
		bottom := min(top+1, height-1)
		wy := uint32(math.Round((sourceY - float64(top)) * 256))
		invWy := 256 - wy
		dstRow := y * result.Stride
		for x := 0; x < newWidth; x++ {
			left, right := xLeft[x], xRight[x]
			wx := xWeight[x]
			invWx := 256 - wx
			c00 := color.NRGBAModel.Convert(src.At(bounds.Min.X+left, bounds.Min.Y+top)).(color.NRGBA)
			c10 := color.NRGBAModel.Convert(src.At(bounds.Min.X+right, bounds.Min.Y+top)).(color.NRGBA)
			c01 := color.NRGBAModel.Convert(src.At(bounds.Min.X+left, bounds.Min.Y+bottom)).(color.NRGBA)
			c11 := color.NRGBAModel.Convert(src.At(bounds.Min.X+right, bounds.Min.Y+bottom)).(color.NRGBA)
			off := dstRow + x*4
			result.Pix[off] = bilinearFixed(c00.R, c10.R, c01.R, c11.R, wx, invWx, wy, invWy)
			result.Pix[off+1] = bilinearFixed(c00.G, c10.G, c01.G, c11.G, wx, invWx, wy, invWy)
			result.Pix[off+2] = bilinearFixed(c00.B, c10.B, c01.B, c11.B, wx, invWx, wy, invWy)
			result.Pix[off+3] = bilinearFixed(c00.A, c10.A, c01.A, c11.A, wx, invWx, wy, invWy)
		}
	}
	return result
}

func resizeNRGBAFast(src, dst *image.NRGBA, bounds image.Rectangle, height, newWidth, newHeight int, scaleY, maxY float64, xLeft, xRight []int, xWeight []uint32) {
	pix := src.Pix
	dstPix := dst.Pix
	for y := 0; y < newHeight; y++ {
		sourceY := clampFloat((float64(y)+0.5)*scaleY-0.5, 0, maxY)
		top := int(math.Floor(sourceY))
		bottom := min(top+1, height-1)
		wy := uint32(math.Round((sourceY - float64(top)) * 256))
		invWy := 256 - wy
		topRow := src.PixOffset(bounds.Min.X, bounds.Min.Y+top)
		botRow := src.PixOffset(bounds.Min.X, bounds.Min.Y+bottom)
		dstRow := y * dst.Stride
		for x := 0; x < newWidth; x++ {
			o00 := topRow + xLeft[x]*4
			o10 := topRow + xRight[x]*4
			o01 := botRow + xLeft[x]*4
			o11 := botRow + xRight[x]*4
			wx := xWeight[x]
			invWx := 256 - wx
			off := dstRow + x*4
			dstPix[off] = bilinearFixed(pix[o00], pix[o10], pix[o01], pix[o11], wx, invWx, wy, invWy)
			dstPix[off+1] = bilinearFixed(pix[o00+1], pix[o10+1], pix[o01+1], pix[o11+1], wx, invWx, wy, invWy)
			dstPix[off+2] = bilinearFixed(pix[o00+2], pix[o10+2], pix[o01+2], pix[o11+2], wx, invWx, wy, invWy)
			dstPix[off+3] = bilinearFixed(pix[o00+3], pix[o10+3], pix[o01+3], pix[o11+3], wx, invWx, wy, invWy)
		}
	}
}

func unpremulRGBA(pix []byte, off int) (r, g, b, a uint8) {
	a = pix[off+3]
	if a == 255 {
		return pix[off], pix[off+1], pix[off+2], 255
	}
	if a == 0 {
		return 0, 0, 0, 0
	}
	r = uint8((uint32(pix[off])*255 + uint32(a)/2) / uint32(a))
	g = uint8((uint32(pix[off+1])*255 + uint32(a)/2) / uint32(a))
	b = uint8((uint32(pix[off+2])*255 + uint32(a)/2) / uint32(a))
	return r, g, b, a
}

func resizeRGBAFast(src *image.RGBA, dst *image.NRGBA, bounds image.Rectangle, height, newWidth, newHeight int, scaleY, maxY float64, xLeft, xRight []int, xWeight []uint32) {
	pix := src.Pix
	dstPix := dst.Pix
	for y := 0; y < newHeight; y++ {
		sourceY := clampFloat((float64(y)+0.5)*scaleY-0.5, 0, maxY)
		top := int(math.Floor(sourceY))
		bottom := min(top+1, height-1)
		wy := uint32(math.Round((sourceY - float64(top)) * 256))
		invWy := 256 - wy
		topRow := src.PixOffset(bounds.Min.X, bounds.Min.Y+top)
		botRow := src.PixOffset(bounds.Min.X, bounds.Min.Y+bottom)
		dstRow := y * dst.Stride
		for x := 0; x < newWidth; x++ {
			r00, g00, b00, a00 := unpremulRGBA(pix, topRow+xLeft[x]*4)
			r10, g10, b10, a10 := unpremulRGBA(pix, topRow+xRight[x]*4)
			r01, g01, b01, a01 := unpremulRGBA(pix, botRow+xLeft[x]*4)
			r11, g11, b11, a11 := unpremulRGBA(pix, botRow+xRight[x]*4)
			wx := xWeight[x]
			invWx := 256 - wx
			off := dstRow + x*4
			dstPix[off] = bilinearFixed(r00, r10, r01, r11, wx, invWx, wy, invWy)
			dstPix[off+1] = bilinearFixed(g00, g10, g01, g11, wx, invWx, wy, invWy)
			dstPix[off+2] = bilinearFixed(b00, b10, b01, b11, wx, invWx, wy, invWy)
			dstPix[off+3] = bilinearFixed(a00, a10, a01, a11, wx, invWx, wy, invWy)
		}
	}
}

func resizeYCbCrFast(src *image.YCbCr, dst *image.NRGBA, bounds image.Rectangle, height, newWidth, newHeight int, scaleY, maxY float64, xLeft, xRight []int, xWeight []uint32) {
	dstPix := dst.Pix
	for y := 0; y < newHeight; y++ {
		sourceY := clampFloat((float64(y)+0.5)*scaleY-0.5, 0, maxY)
		top := int(math.Floor(sourceY))
		bottom := min(top+1, height-1)
		wy := uint32(math.Round((sourceY - float64(top)) * 256))
		invWy := 256 - wy
		syTop := bounds.Min.Y + top
		syBot := bounds.Min.Y + bottom
		dstRow := y * dst.Stride
		for x := 0; x < newWidth; x++ {
			sxL := bounds.Min.X + xLeft[x]
			sxR := bounds.Min.X + xRight[x]
			yi00 := src.YOffset(sxL, syTop)
			ci00 := src.COffset(sxL, syTop)
			r00, g00, b00 := color.YCbCrToRGB(src.Y[yi00], src.Cb[ci00], src.Cr[ci00])

			yi10 := src.YOffset(sxR, syTop)
			ci10 := src.COffset(sxR, syTop)
			r10, g10, b10 := color.YCbCrToRGB(src.Y[yi10], src.Cb[ci10], src.Cr[ci10])

			yi01 := src.YOffset(sxL, syBot)
			ci01 := src.COffset(sxL, syBot)
			r01, g01, b01 := color.YCbCrToRGB(src.Y[yi01], src.Cb[ci01], src.Cr[ci01])

			yi11 := src.YOffset(sxR, syBot)
			ci11 := src.COffset(sxR, syBot)
			r11, g11, b11 := color.YCbCrToRGB(src.Y[yi11], src.Cb[ci11], src.Cr[ci11])

			wx := xWeight[x]
			invWx := 256 - wx
			off := dstRow + x*4
			dstPix[off] = bilinearFixed(r00, r10, r01, r11, wx, invWx, wy, invWy)
			dstPix[off+1] = bilinearFixed(g00, g10, g01, g11, wx, invWx, wy, invWy)
			dstPix[off+2] = bilinearFixed(b00, b10, b01, b11, wx, invWx, wy, invWy)
			dstPix[off+3] = 255
		}
	}
}

func bilinearFixed(c00, c10, c01, c11 uint8, wx, invWx, wy, invWy uint32) uint8 {
	top := uint32(c00)*invWx + uint32(c10)*wx
	bottom := uint32(c01)*invWx + uint32(c11)*wx
	return uint8((top*invWy + bottom*wy + 32768) >> 16)
}

func clampFloat(value, low, high float64) float64 {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

func min(left, right int) int {
	if left < right {
		return left
	}
	return right
}

func max(left, right int) int {
	if left > right {
		return left
	}
	return right
}
