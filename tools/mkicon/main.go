// mkicon 把生成的图标图清理为正式应用图标：裁掉底部水印区域，
// 再等比缩放回 1024×1024，输出 icon/icon.png。
//
// 用法：go run ./tools/mkicon <输入.png> [裁掉底部像素数，默认 84]
package main

import (
	"image"
	"image/png"
	"os"

	"golang.org/x/image/draw"
)

func main() {
	in, out := os.Args[1], "icon/icon.png"
	cropBottom := 84
	if len(os.Args) > 2 {
		n := 0
		for _, c := range os.Args[2] {
			if c < '0' || c > '9' {
				continue
			}
			n = n*10 + int(c-'0')
		}
		if n > 0 {
			cropBottom = n
		}
	}
	f, err := os.Open(in)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	src, err := png.Decode(f)
	if err != nil {
		panic(err)
	}
	b := src.Bounds()
	// 裁掉底部（水印所在），保持左上对齐。
	rect := image.Rect(0, 0, b.Dx(), b.Dy()-cropBottom)
	dst := image.NewRGBA(image.Rect(0, 0, 1024, 1024))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, rect, draw.Over, nil)
	outF, err := os.Create(out)
	if err != nil {
		panic(err)
	}
	defer outF.Close()
	if err := png.Encode(outF, dst); err != nil {
		panic(err)
	}
}
