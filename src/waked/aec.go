package main

// nlmsAEC — 利用 hw:0,1 的 2 路扬声器回环做双通道 NLMS 回声消除。
//
// 背景：播放歌曲/相声时，喇叭外放被 6 路麦克风拾回，原先靠「高分贝门限 + 抬高
// DTW 阈值」硬扛，实测唤醒词分数被音乐抬到 19+（阈值 18.5）而无法唤醒。
// 本机 hw:0,1 八通道里 ch0..5 为 6 路麦、ch6/ch7 恰为扬声器左右声道回环，
// 直接拿回环当参考做自适应滤波，实测可把音乐回声压低 16~25 dB，
// 唤醒词在音乐中也能落回阈值以下（离线实测 13.1 vs 无 AEC 19.3）。
//
// 只做线性回声消除；结构极简单（无频域转换），每秒 16k 点 × 2 路 × 256 抽头，
// 在 MT8516 上开销很小。

type nlmsAEC struct {
	taps  int
	mu    float64
	wL    []float64 // 反转权重：w[k] 乘 ref[n-(taps-1-k)]
	wR    []float64
	histL []float64 // 上一块末尾 taps-1 个参考样本
	histR []float64
	extL  []float64 // hist + 当前块，便于滑动窗口连续取数
	extR  []float64
}

func newNLMSAEC(taps int, mu float64) *nlmsAEC {
	return &nlmsAEC{
		taps:  taps,
		mu:    mu,
		wL:    make([]float64, taps),
		wR:    make([]float64, taps),
		histL: make([]float64, taps-1),
		histR: make([]float64, taps-1),
	}
}

// processBlock 对一块 16k 单声道麦克风样本做回声消除。
// mic/refL/refR 使用同一量纲（这里统一用 int16 满幅=32768 的浮点单位），
// 返回值追加到 dst 并返回（输出为 int16 采样，超出范围饱和）。
func (a *nlmsAEC) processBlock(mic, refL, refR []float64, dst []int16) []int16 {
	n := len(mic)
	if n == 0 {
		return dst
	}
	taps := a.taps
	need := taps - 1 + n
	if cap(a.extL) < need {
		a.extL = make([]float64, need)
		a.extR = make([]float64, need)
	} else {
		a.extL = a.extL[:need]
		a.extR = a.extR[:need]
	}
	copy(a.extL, a.histL)
	copy(a.extR, a.histR)
	copy(a.extL[taps-1:], refL[:n])
	copy(a.extR[taps-1:], refR[:n])

	wL, wR := a.wL, a.wR
	extL, extR := a.extL, a.extR

	// 初始窗口能量，之后逐样本 O(1) 滑窗更新
	norm := 0.0
	for k := 0; k < taps; k++ {
		x, y := extL[k], extR[k]
		norm += x*x + y*y
	}

	for i := 0; i < n; i++ {
		vL := extL[i : i+taps]
		vR := extR[i : i+taps]
		var yhat float64
		for k := 0; k < taps; k++ {
			yhat += wL[k]*vL[k] + wR[k]*vR[k]
		}
		e := mic[i] - yhat
		if e > 32767 {
			dst = append(dst, 32767)
		} else if e < -32768 {
			dst = append(dst, -32768)
		} else if e >= 0 {
			dst = append(dst, int16(e+0.5))
		} else {
			dst = append(dst, int16(e-0.5))
		}

		if norm > 1e-12 {
			g := a.mu * e / (norm + 1e-6)
			for k := 0; k < taps; k++ {
				wL[k] += g * vL[k]
				wR[k] += g * vR[k]
			}
		}
		if i+1 < n {
			norm += extL[i+taps]*extL[i+taps] - extL[i]*extL[i]
			norm += extR[i+taps]*extR[i+taps] - extR[i]*extR[i]
			if norm < 1e-12 {
				norm = 0
			}
		}
	}

	if taps > 1 {
		copy(a.histL, extL[n:n+taps-1])
		copy(a.histR, extR[n:n+taps-1])
	}
	return dst
}
