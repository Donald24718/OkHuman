// 纯代码赛博朋克完整版：120 BPM、A 小调、Am-F-C-G 进行，40 小节 = 80s
// 段落：0-3 前奏 / 4-15 主段 / 16-19 breakdown / 20-27 副歌 / 28-31 鼓solo / 32-38 最终段 / 39 尾奏
// 声部：4-on-the-floor 底鼓、拍手、离拍+16分踩镲、八分贝斯、失谐 saw pad(侧链)、12-bit 碎化琶音(乒乓)、激光 zap
package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"time"
)

const (
	sr  = 44100
	tot = 40 // 小节数，1 小节 2s
)

func main() {
	t0 := time.Now()
	nb := sr * 2 // 每小节采样数 88200
	n := nb * tot

	drumsL := make([]float64, n)
	drumsR := make([]float64, n)
	bassL := make([]float64, n)
	bassR := make([]float64, n)
	bedL := make([]float64, n)
	bedR := make([]float64, n)

	rng := rand.New(rand.NewSource(42))

	add := func(buf []float64, i int, seg []float64, g float64) {
		for k, v := range seg {
			if i+k >= n {
				break
			}
			buf[i+k] += v * g
		}
	}

	saw := func(f float64, count int, harm int) []float64 {
		out := make([]float64, count)
		ph := make([]float64, harm)
		dph := make([]float64, harm)
		for k := 0; k < harm; k++ {
			dph[k] = 2 * math.Pi * f * float64(k+1) / sr
		}
		for i := 0; i < count; i++ {
			s := 0.0
			for k := 0; k < harm; k++ {
				ph[k] += dph[k]
				s += math.Sin(ph[k]) / float64(k+1)
			}
			out[i] = s * 4 / math.Pi
		}
		return out
	}

	sine := func(f float64, count int) []float64 {
		out := make([]float64, count)
		ph := 0.0
		dph := 2 * math.Pi * f / sr
		for i := 0; i < count; i++ {
			ph += dph
			out[i] = math.Sin(ph)
		}
		return out
	}

	sq := func(f float64, count int) []float64 {
		out := make([]float64, count)
		ph := 0.0
		dph := 2 * math.Pi * f / sr
		for i := 0; i < count; i++ {
			ph += dph
			if ph >= 2*math.Pi {
				ph -= 2 * math.Pi
			}
			if ph < math.Pi {
				out[i] = 1
			} else {
				out[i] = -1
			}
		}
		return out
	}

	noisy := func(count int) []float64 {
		out := make([]float64, count)
		for i := range out {
			out[i] = (rng.Float64() - 0.5) * 2
		}
		return out
	}

	expEnv := func(count int, tau float64, attack float64) []float64 {
		out := make([]float64, count)
		a := int(sr * attack)
		for i := 0; i < count; i++ {
			v := math.Exp(-float64(i) / (sr * tau))
			if i < a {
				v *= float64(i) / float64(a)
			}
			out[i] = v
		}
		return out
	}

	// 段落标记
	full := make([]bool, tot)     // 全鼓组
	kickOnly := make([]bool, tot) // 只底鼓
	bassOn := make([]bool, tot)
	arpOn := make([]bool, tot)
	arpHot := make([]bool, tot) // 副歌后加密：16 分镲 + 高八度琶音
	for b := 4; b < 16; b++ {
		full[b], bassOn[b], arpOn[b] = true, true, true
	}
	for b := 16; b < 20; b++ {
		arpOn[b] = true
	}
	for b := 20; b < 28; b++ {
		full[b], bassOn[b], arpOn[b] = true, true, true
	}
	for b := 28; b < 32; b++ {
		kickOnly[b], arpOn[b] = true, true
	}
	for b := 32; b < 39; b++ {
		full[b], bassOn[b], arpOn[b], arpHot[b] = true, true, true, true
	}
	arpOn[0], arpOn[1] = true, true // 前奏稀疏琶音（仅八分密度）

	type chord struct {
		root float64
		tri  [3]float64
		arp  [4]float64
	}
	chords := []chord{
		{55.00, [3]float64{110.00, 130.81, 164.81}, [4]float64{220.00, 261.63, 329.63, 440.00}},
		{43.65, [3]float64{174.61, 220.00, 261.63}, [4]float64{174.61, 220.00, 261.63, 349.23}},
		{65.41, [3]float64{261.63, 329.63, 392.00}, [4]float64{261.63, 329.63, 392.00, 523.25}},
		{49.00, [3]float64{196.00, 246.94, 293.66}, [4]float64{196.00, 246.94, 293.66, 392.00}},
	}

	// pad 包络（每小节重触发）
	envbar := make([]float64, nb)
	att := sr * 12 / 100
	rel := sr * 6 / 100
	for i := 0; i < nb; i++ {
		v := 1.0
		if i < att {
			v = float64(i) / float64(att)
		} else if i >= nb-rel {
			v = float64(nb-1-i) / float64(rel)
		}
		envbar[i] = v
	}

	for b := 0; b < tot; b++ {
		i0 := b * nb
		ch := chords[b%4]

		// pad：全程，左右失谐
		for _, f := range ch.tri {
			segL := saw(f*0.997, nb, 8)
			segR := saw(f*1.003, nb, 8)
			for i := 0; i < nb; i++ {
				v := envbar[i] * 0.11
				bedL[i0+i] += segL[i] * v
				bedR[i0+i] += segR[i] * v
			}
		}

		if bassOn[b] {
			for k := 0; k < 8; k++ {
				f := ch.root
				if k == 7 {
					f = ch.tri[2]
				}
				c := sr / 4
				sseg := saw(f, c, 6)
				sub := sine(f, c)
				env := expEnv(c, 0.10, 0.004)
				i := i0 + k*c/4
				for j := 0; j < c; j++ {
					v := (sseg[j]*0.5 + sub[j]*0.6) * env[j] * 0.5
					bassL[i+j] += v * 0.9
					bassR[i+j] += v * 0.9
				}
			}
		}

		// 底鼓
		if full[b] || kickOnly[b] {
			for beat := 0; beat < 4; beat++ {
				i := i0 + beat*sr/2
				c := sr * 4 / 10
				kick := make([]float64, c)
				ph := 0.0
				for j := 0; j < c; j++ {
					f := 45 + 90*math.Exp(-float64(j)/(sr*0.012))
					ph += 2 * math.Pi * f / sr
					v := math.Sin(ph) * math.Exp(-float64(j)/(sr*0.11))
					if j < sr/500 {
						v += (rng.Float64() - 0.5) * 1.5 * math.Exp(-float64(j)/(sr*0.0015))
					}
					kick[j] = v * 0.9
				}
				add(drumsL, i, kick, 1)
				add(drumsR, i, kick, 1)
			}
		}

		if full[b] {
			// 拍手 2/4
			for _, tb := range []float64{0.5, 1.5} {
				c := sr / 4
				env := expEnv(c, 0.05, 0.001)
				nz := noisy(c)
				s := make([]float64, c)
				for j := range s {
					s[j] = nz[j] * env[j]
				}
				clap := make([]float64, c)
				prev := 0.0
				for j := range s {
					clap[j] = s[j] - prev
					prev = s[j]
				}
				add(drumsL, i0+int(tb*float64(sr)), clap, 0.32)
				add(drumsR, i0+int(tb*float64(sr)), clap, 0.32)
			}
			// 离拍镲
			for _, tb := range []float64{0.25, 0.75, 1.25, 1.75} {
				c := sr * 8 / 100
				env := expEnv(c, 0.012, 0.0005)
				nz := noisy(c)
				s := make([]float64, c)
				for j := range s {
					s[j] = nz[j] * env[j]
				}
				hat := make([]float64, c)
				prev := 0.0
				for j := range s {
					hat[j] = s[j] - prev
					prev = s[j]
				}
				add(drumsL, i0+int(tb*float64(sr)), hat, 0.16)
				add(drumsR, i0+int(tb*float64(sr)), hat, 0.36)
			}
			// 小节尾开镲
			{
				c := sr * 3 / 10
				env := expEnv(c, 0.05, 0.001)
				nz := noisy(c)
				s := make([]float64, c)
				for j := range s {
					s[j] = nz[j] * env[j]
				}
				hat := make([]float64, c)
				prev := 0.0
				for j := range s {
					hat[j] = s[j] - prev
					prev = s[j]
				}
				add(drumsL, i0+sr*1875/1000, hat, 0.14)
				add(drumsR, i0+sr*1875/1000, hat, 0.31)
			}
			// 最终段：16 分镲加密
			if arpHot[b] {
				for k := 0; k < 16; k++ {
					c := sr * 3 / 100
					env := expEnv(c, 0.008, 0.0005)
					nz := noisy(c)
					s := make([]float64, c)
					for j := range s {
						s[j] = nz[j] * env[j]
					}
					hat := make([]float64, c)
					prev := 0.0
					for j := range s {
						hat[j] = s[j] - prev
						prev = s[j]
					}
					add(drumsL, i0+k*sr/8, hat, 0.10)
					add(drumsR, i0+k*sr/8, hat, 0.22)
				}
			}
		}

		if arpOn[b] {
			pattern := [16]int{0, 1, 2, 3, 2, 1, 0, 1, 2, 3, 2, 1, 0, 1, 2, 3}
			sparse := b < 4 // 前奏只走八分
			for k := 0; k < 16; k++ {
				if sparse && k%2 == 1 {
					continue
				}
				f := ch.arp[pattern[k]]
				c := sr * 14 / 100
				seg := sq(f, c)
				env := expEnv(c, 0.045, 0.004)
				out := make([]float64, c)
				for j := range out {
					v := seg[j] * env[j] * 0.42
					out[j] = math.Round(v*2048) / 2048
				}
				pan := 0.72
				if k%2 == 1 {
					pan = 0.28
				}
				i := i0 + k*sr/8
				for j := range out {
					if i+j >= n {
						break
					}
					bedL[i+j] += out[j] * pan
					bedR[i+j] += out[j] * (1 - pan)
				}
				// 最终段叠高八度琶音
				if arpHot[b] {
					seg2 := sq(f*2, c)
					out2 := make([]float64, c)
					for j := range out2 {
						out2[j] = seg2[j] * env[j] * 0.18
					}
					pan2 := 0.28
					if k%2 == 1 {
						pan2 = 0.72
					}
					for j := range out2 {
						if i+j >= n {
							break
						}
						bedL[i+j] += out2[j] * pan2
						bedR[i+j] += out2[j] * (1 - pan2)
					}
				}
			}
		}
	}

	// 激光 zap：breakdown 头(16)、最终段头(32)
	zap := func(b int) {
		c := sr / 2
		ph := 0.0
		for j := 0; j < c; j++ {
			f := 200 + 2400*math.Exp(-float64(j)/(sr*0.08))
			ph += 2 * math.Pi * f / sr
			v := math.Exp(-float64(j)/(sr*0.15)) * 0.3
			if math.Sin(ph) < 0 {
				v = -v
			}
			ii := b*nb + j
			if ii < n {
				bedL[ii] += v
			}
		}
	}
	zap(16)
	zap(32)

	// riser：段落切换前两小节尾 0.4s 噪声 swell（bar 3、19、31 的结尾）
	riser := func(bEnd int) {
		c := sr * 4 / 10
		nz := noisy(c)
		i0 := bEnd*nb - c
		for j := range nz {
			v := nz[j] * float64(j) / float64(c) * float64(j) / float64(c) * 0.18
			if i0+j < n {
				drumsL[i0+j] += v
				drumsR[i0+j] += v
			}
		}
	}
	riser(4)
	riser(20)
	riser(32)

	// 开头噪声 swell
	{
		c := sr * 4 / 10
		nz := noisy(c)
		for j := range nz {
			v := nz[j] * float64(j) / float64(c) * float64(j) / float64(c) * 0.15
			drumsL[j] += v
			drumsR[j] += v
		}
	}

	// 侧链：所有底鼓位压 55%、0.35s 恢复
	duck := make([]float64, n)
	for i := range duck {
		duck[i] = 1.0
	}
	span := sr * 35 / 100
	for b := 0; b < tot; b++ {
		if !(full[b] || kickOnly[b]) {
			continue
		}
		for beat := 0; beat < 4; beat++ {
			i0 := b*nb + beat*sr/2
			for j := 0; j < span && i0+j < n; j++ {
				duck[i0+j] *= 1 - 0.55*math.Exp(-float64(j)/(sr*0.12))
			}
		}
	}

	outL := make([]float64, n)
	outR := make([]float64, n)
	peak := 0.0
	fadeIn := sr * 15 / 10
	fadeOut := sr * 25 / 10
	for i := 0; i < n; i++ {
		l := math.Tanh(1.6 * (drumsL[i] + bassL[i] + bedL[i]*duck[i]))
		r := math.Tanh(1.6 * (drumsR[i] + bassR[i] + bedR[i]*duck[i]))
		if i < fadeIn {
			l *= float64(i) / float64(fadeIn)
			r *= float64(i) / float64(fadeIn)
		}
		if i >= n-fadeOut {
			g := float64(n-1-i) / float64(fadeOut)
			l *= g
			r *= g
		}
		outL[i], outR[i] = l, r
		if a := math.Abs(l); a > peak {
			peak = a
		}
		if a := math.Abs(r); a > peak {
			peak = a
		}
	}
	g := 0.89 / peak

	out := "../sounds/cyberpunk_full.wav" // 在 sfxgen/ 目录运行；可用参数 1 覆盖
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	if dir := filepath.Dir(out); dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			panic(err)
		}
	}
	f, err := os.Create(out)
	if err != nil {
		panic(err)
	}
	w := bufio.NewWriter(f)
	hdr := make([]byte, 44)
	datSize := uint32(n * 4)
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], 36+datSize)
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1)
	binary.LittleEndian.PutUint16(hdr[22:24], 2)
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(sr))
	binary.LittleEndian.PutUint32(hdr[28:32], uint32(sr)*4)
	binary.LittleEndian.PutUint16(hdr[32:34], 4)
	binary.LittleEndian.PutUint16(hdr[34:36], 16)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], datSize)
	w.Write(hdr)
	pcm := make([]byte, 4)
	for i := 0; i < n; i++ {
		l := int32(outL[i] * g * 32767)
		r := int32(outR[i] * g * 32767)
		binary.LittleEndian.PutUint32(pcm, uint32(uint16(uint16(l)))|uint32(uint16(uint16(r)))<<16)
		w.Write(pcm)
	}
	w.Flush()
	f.Close()
	fmt.Printf("wrote cyberpunk_full.wav %d frames (%ds) in %s\n", n, tot*2, time.Since(t0).Round(time.Millisecond))
}
