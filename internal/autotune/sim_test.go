package autotune

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
)

type simScenario struct {
	name            string
	durationSec     int
	mtu             uint64
	baseRTT         time.Duration
	outerOverhead   float64
	sndbufCapSec    float64 // max socket unsent queue in seconds of initial cap
	initialUnsentS  float64 // busy start backlog (seconds of cap); 0 = quiet start
	quietStartSec   int     // initial quiet period before bulk load starts
	capBPS          func(sec int) float64
	demandBPS       func(sec int) float64 // inner offered demand; 0 = pause
	publicLoss      float64               // outer WAN random packet loss fraction
	rwndSpikeEvery  int                   // inject minor RwndUS spike every N sec (0=off)
	rwndSpikeUS     uint64
	cakeRTTOverdrop bool // simulate inner CUBIC overdrop when RTT >> CAKE 100ms
	stepEventSec    int  // optional event timestamp for recovery timing
}

type simResult struct {
	name             string
	unshapedThruMbps float64
	shapedThruMbps   float64
	retentionPct     float64
	unshapedWaitP50  float64 // ms
	unshapedWaitP95  float64 // ms
	shapedWaitP50    float64 // ms
	shapedWaitP95    float64 // ms
	unshapedRTTP95   float64 // ms excess over baseRTT
	shapedRTTP95     float64 // ms excess over baseRTT
	firstTrialSec    int     // -1 if never
	firstVerifySec   int     // -1 if never
	shapedPct        float64
	holdPct          float64
	withdraws        map[string]int
	totalWithdraws   int
	postEventMetric  string
	stepUpRecSec     int
	postDownWaitP95  float64
}

func runClosedLoopSim(sc simScenario, enableControl bool) (simResult, []float64, []float64, []float64) {
	rng := rand.New(rand.NewPCG(42, 1337))
	mtu := sc.mtu
	if mtu == 0 {
		mtu = 1400
	}
	gamma := sc.outerOverhead
	if gamma == 0 {
		gamma = 1.07
	}
	initCap := sc.capBPS(0)
	sndbufMax := initCap / 8 * sc.sndbufCapSec
	if sndbufMax < 65536 {
		sndbufMax = 65536
	}

	var ctrl Control
	now := time.Unix(1_700_000_000, 0)

	var (
		txBytes, dequeuedBytes, tinBytes uint64
		packets, drops                   uint64
		sentBytes, ackedBytes            uint64
		retrans, segments                uint64
		cakeBacklog                      float64
		unsent                           float64
		inflight                         float64
		busyUS, rwndUS, sndbufUS         uint64
		cakeRateBPS                      uint64 // 0 = unlimited (prepared cake/7f01:)
		innerRateFactor                  = 1.05
		congestedStart                   = sc.quietStartSec
	)

	if sc.initialUnsentS > 0 && sc.quietStartSec == 0 {
		unsent = initCap / 8 * sc.initialUnsentS
	}

	// Pre-seed non-zero counters for an established session.
	ackedBytes = 100_000
	sentBytes = 100_000
	segments = 100
	txBytes = 90_000
	dequeuedBytes = 90_000
	tinBytes = 90_000
	packets = 80

	res := simResult{
		name:           sc.name,
		firstTrialSec:  -1,
		firstVerifySec: -1,
		stepUpRecSec:   -1,
		withdraws:      map[string]int{},
	}

	var (
		thruSeries []float64
		waitSeries []float64
		rttSeries  []float64
		shapedCnt  int
		holdCnt    int
		activeCnt  int
		prevPath   uint64
	)

	initSample := Sample{
		QueueStats: QueueStats{MTU: mtu, CakeBPS: 0, TinBytes: new(tinBytes), ECNMarks: new(uint64(0))},
		TCP: &ocserv.TCPInfo{
			BusyUS: busyUS, RwndUS: rwndUS, SndbufUS: sndbufUS,
			SendWindow: new(uint32(2_000_000)), TotalRTO: new(uint16(0)),
		},
		At: now, TUNAt: now, QueueAt: now,
		RTT:   sc.baseRTT,
		Acked: ackedBytes, Sent: sentBytes, Unsent: uint64(unsent),
		Retrans: retrans, Segments: segments,
		TX: txBytes, Dequeued: dequeuedBytes, Packets: packets, Drops: drops, Backlog: 0,
		Queue: "cake/7f01:", Delay: 0, Peak: 0,
		Eligible: true, QueueValid: true, DelayValid: true,
		PathKey: "wan-exit",
	}
	if enableControl {
		ctrl.Step(initSample)
	}

	const subSteps = 100
	const dt = 1.0 / subSteps

	for sec := 1; sec <= sc.durationSec; sec++ {
		now = now.Add(time.Second)
		capBPS := sc.capBPS(sec)
		demBPS := sc.demandBPS(sec)
		capBytesPerSec := capBPS / 8.0

		var secAcked, secTX uint64
		var peakDelaySec, sumDelaySec float64
		var delaySamples int
		var secDrops uint64
		var caState uint8
		appLimited := false

		// Mild BBR 8-RTT ProbeBW natural fluctuation (+/-3%).
		bbrCycle := 1.0 + 0.03*math.Sin(float64(sec)*0.9)
		if sc.publicLoss > 0 {
			if rng.Float64() < sc.publicLoss*18 {
				caState = 3
			}
			bbrCycle *= 1.0 - sc.publicLoss*1.5
		}

		prevBusy, prevSndbuf := busyUS, sndbufUS
		for range subSteps {
			var offerBytes float64
			if demBPS <= 0 {
				offerBytes = 0
				appLimited = true
			} else if cakeRateBPS > 0 {
				targetOffer := (float64(cakeRateBPS) / 8.0) * innerRateFactor
				maxOffer := demBPS / 8.0
				offerBytes = min(targetOffer, maxOffer) * dt
				innerRateFactor = min(1.18, innerRateFactor+0.002)
			} else {
				offerBytes = (demBPS / 8.0) * dt
			}

			if offerBytes > 0 {
				enq := uint64(math.Round(offerBytes))
				tinBytes += enq
				cakeBacklog += float64(enq)
			}

			var deqBudget float64
			if cakeRateBPS > 0 {
				deqBudget = (float64(cakeRateBPS) / 8.0) * dt
			} else {
				deqBudget = (demBPS / 8.0) * dt * 1.5
			}

			freeSndbuf := max(0.0, sndbufMax-unsent)
			maxReadBySndbuf := freeSndbuf / gamma
			if cakeRateBPS == 0 && demBPS > 0 && offerBytes > maxReadBySndbuf {
				excess := offerBytes - maxReadBySndbuf
				if cakeBacklog >= excess {
					cakeBacklog -= excess
					if tinBytes >= uint64(excess) {
						tinBytes -= uint64(excess)
					}
				}
				sndbufUS += uint64(dt * 1e6)
			}

			deq := min(cakeBacklog, deqBudget)
			if cakeRateBPS == 0 && deq > maxReadBySndbuf {
				deq = maxReadBySndbuf
			}
			deqU := uint64(math.Round(deq))
			if float64(deqU) > cakeBacklog {
				deqU = uint64(cakeBacklog)
			}
			cakeBacklog -= float64(deqU)
			dequeuedBytes += deqU
			txBytes += deqU
			secTX += deqU

			if deqU > 0 {
				packets += max(uint64(1), deqU/mtu)
			}

			if cakeRateBPS > 0 && cakeBacklog > 0 {
				sojourn := cakeBacklog / (float64(cakeRateBPS) / 8.0)
				sumDelaySec += sojourn
				delaySamples++
				if sojourn > peakDelaySec {
					peakDelaySec = sojourn
				}
				dropThresh := 0.006
				dropProb := 0.0
				if sojourn > dropThresh {
					dropProb = min(0.25, (sojourn-dropThresh)/0.05)
					if sc.cakeRTTOverdrop && sc.baseRTT >= 180*time.Millisecond {
						dropProb = min(0.50, dropProb*2.2)
					}
				}
				if dropProb > 0 && cakeBacklog >= float64(mtu) && rng.Float64() < dropProb {
					cakeBacklog -= float64(mtu)
					drops++
					secDrops++
					if sc.cakeRTTOverdrop && sc.baseRTT >= 180*time.Millisecond {
						innerRateFactor = max(0.96, innerRateFactor-0.025)
					} else {
						innerRateFactor = max(0.95, innerRateFactor-0.06)
					}
				}
			} else if cakeBacklog > 0 && demBPS > 0 {
				sojourn := cakeBacklog / max(1.0, demBPS/8.0)
				sumDelaySec += sojourn
				delaySamples++
				if sojourn > peakDelaySec {
					peakDelaySec = sojourn
				}
			}

			unsent += float64(deqU) * gamma

			wireCap := capBytesPerSec * bbrCycle * dt
			if unsent > 0 {
				busyUS += uint64(dt * 1e6)
			}
			sendNow := min(unsent, wireCap)
			unsent -= sendNow
			inflight += sendNow
			sentU := uint64(math.Round(sendNow))
			sentBytes += sentU
			if sentU > 0 {
				segments += max(uint64(1), sentU/mtu)
			}

			ackNow := min(inflight, wireCap)
			inflight -= ackNow
			ackU := uint64(math.Round(ackNow))
			ackedBytes += ackU
			secAcked += ackU

			if sc.publicLoss > 0 && sentU > 0 {
				expectedLossPkts := (float64(sentU) / float64(mtu)) * sc.publicLoss
				if rng.Float64() < expectedLossPkts {
					retrans++
				}
			}
		}

		if secDrops == 0 && cakeRateBPS > 0 {
			tinBytes = dequeuedBytes + uint64(math.Round(cakeBacklog))
		}
		if sc.rwndSpikeEvery > 0 && sec%sc.rwndSpikeEvery == 0 && busyUS-prevBusy >= sc.rwndSpikeUS {
			rwndUS += sc.rwndSpikeUS
			if maxSnd := (busyUS - prevBusy) - sc.rwndSpikeUS; sndbufUS-prevSndbuf > maxSnd {
				sndbufUS = prevSndbuf + maxSnd
			}
		}

		var rttExcess time.Duration
		if unsent > 4096 {
			loadRatio := min(1.0, unsent/(capBytesPerSec*0.5+1))
			rttExcess = time.Duration(float64(sc.baseRTT)*0.28*loadRatio) + time.Duration(18.0*loadRatio)*time.Millisecond
		} else if demBPS > 0 && cakeRateBPS > 0 {
			rttExcess = 5 * time.Millisecond
		}
		if sc.publicLoss > 0 {
			rttExcess += time.Duration(rng.Float64()*8.0) * time.Millisecond
		}
		curRTT := sc.baseRTT + rttExcess

		avgDelay := time.Duration(0)
		if delaySamples > 0 {
			avgDelay = time.Duration((sumDelaySec / float64(delaySamples)) * float64(time.Second))
		}
		peakDelay := time.Duration(peakDelaySec * float64(time.Second))

		if demBPS == 0 || (unsent <= 4096 && float64(secAcked) < capBytesPerSec*0.8) {
			appLimited = true
		}
		if sentBytes < ackedBytes {
			sentBytes = ackedBytes
		}

		s := Sample{
			QueueStats: QueueStats{
				MTU:         mtu,
				CakeBPS:     cakeRateBPS,
				TinBytes:    new(tinBytes),
				ECNMarks:    new(uint64(0)),
				ACKDrops:    new(uint64(0)),
				Overlimits:  new(uint64(0)),
				MemoryLimit: new(uint64(32 << 20)),
			},
			TCP: &ocserv.TCPInfo{
				BusyUS:          busyUS,
				RwndUS:          rwndUS,
				SndbufUS:        sndbufUS,
				CAState:         caState,
				SendWindow:      new(uint32(2_000_000)),
				TotalRTO:        new(uint16(0)),
				MinRTTUS:        uint32(sc.baseRTT.Microseconds()),
				DeliveryRateBPS: secAcked * 8,
			},
			At:         now,
			TUNAt:      now,
			QueueAt:    now,
			RTT:        curRTT,
			Acked:      ackedBytes,
			Sent:       sentBytes,
			Unsent:     uint64(math.Round(unsent)),
			Retrans:    retrans,
			Segments:   segments,
			TX:         txBytes,
			Dequeued:   dequeuedBytes,
			Packets:    packets,
			Drops:      drops,
			Backlog:    uint64(math.Round(cakeBacklog)),
			Queue:      "cake/7f01:",
			Delay:      avgDelay,
			Peak:       peakDelay,
			Eligible:   true,
			QueueValid: true,
			DelayValid: true,
			AppLimited: appLimited,
			PathKey:    "wan-exit",
		}

		if enableControl {
			d := ctrl.Step(s)
			cakeRateBPS = d.Path
			if sec >= congestedStart && demBPS > 0 {
				activeCnt++
				if d.Path != 0 {
					shapedCnt++
					if res.firstTrialSec < 0 {
						res.firstTrialSec = sec - congestedStart
					}
				}
				if ctrl.phase == "hold" {
					holdCnt++
					if res.firstVerifySec < 0 {
						res.firstVerifySec = sec - congestedStart
					}
				}
			}
			if prevPath != 0 && d.Path == 0 {
				res.withdraws[d.Reason]++
				res.totalWithdraws++
			}
			prevPath = d.Path
		}

		thruMbps := float64(secTX) * 8.0 / 1e6
		waitMS := 0.0
		if secAcked > 0 {
			waitMS = unsent / float64(secAcked) * 1000.0
		} else if unsent > 0 {
			waitMS = unsent / max(1.0, capBytesPerSec) * 1000.0
		}
		thruSeries = append(thruSeries, thruMbps)
		waitSeries = append(waitSeries, waitMS)
		rttSeries = append(rttSeries, float64(rttExcess.Microseconds())/1000.0)
	}

	if activeCnt > 0 {
		res.shapedPct = 100.0 * float64(shapedCnt) / float64(activeCnt)
		res.holdPct = 100.0 * float64(holdCnt) / float64(activeCnt)
	}
	return res, thruSeries, waitSeries, rttSeries
}

func simPctile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := slices.Clone(vals)
	slices.Sort(cp)
	idx := int(math.Ceil(p/100.0*float64(len(cp)))) - 1
	return cp[max(0, min(len(cp)-1, idx))]
}

func simMean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}

func evalScenarios() []simScenario {
	return []simScenario{
		{
			name:           "S1_Steady_10M_150ms_600s_BusyStart",
			durationSec:    600,
			baseRTT:        150 * time.Millisecond,
			sndbufCapSec:   1.5,
			initialUnsentS: 1.5,
			capBPS:         func(int) float64 { return 10e6 },
			demandBPS:      func(int) float64 { return 25e6 },
		},
		{
			name:            "S2_Narrowband_3M_220ms_300s_HighRTT",
			durationSec:     300,
			baseRTT:         220 * time.Millisecond,
			sndbufCapSec:    2.0,
			initialUnsentS:  2.0,
			capBPS:          func(int) float64 { return 3e6 },
			demandBPS:       func(int) float64 { return 10e6 },
			cakeRTTOverdrop: true,
		},
		{
			name:           "S3_ModerateQueue_25M_120ms_BusyStart_350ms",
			durationSec:    180,
			baseRTT:        120 * time.Millisecond,
			sndbufCapSec:   0.35,
			initialUnsentS: 0.35,
			capBPS:         func(int) float64 { return 25e6 },
			demandBPS:      func(int) float64 { return 60e6 },
		},
		{
			name:          "S4_StepDown_20M_to_12M_150ms",
			durationSec:   300,
			baseRTT:       150 * time.Millisecond,
			sndbufCapSec:  1.2,
			quietStartSec: 5,
			stepEventSec:  160,
			capBPS: func(sec int) float64 {
				if sec >= 160 {
					return 12e6
				}
				return 20e6
			},
			demandBPS: func(sec int) float64 {
				if sec < 5 {
					return 2e6
				}
				return 40e6
			},
		},
		{
			name:          "S5_StepUp_10M_to_22M_150ms",
			durationSec:   360,
			baseRTT:       150 * time.Millisecond,
			sndbufCapSec:  1.2,
			quietStartSec: 5,
			stepEventSec:  160,
			capBPS: func(sec int) float64 {
				if sec >= 160 {
					return 22e6
				}
				return 10e6
			},
			demandBPS: func(sec int) float64 {
				if sec < 5 {
					return 2e6
				}
				return 40e6
			},
		},
		{
			name:            "S6_LightLoss_0.8pct_10M_180ms",
			durationSec:     300,
			baseRTT:         180 * time.Millisecond,
			sndbufCapSec:    1.2,
			quietStartSec:   5,
			publicLoss:      0.008,
			cakeRTTOverdrop: true,
			capBPS:          func(int) float64 { return 10e6 },
			demandBPS: func(sec int) float64 {
				if sec < 5 {
					return 2e6
				}
				return 25e6
			},
		},
		{
			name:          "S7_DASH_Bursts_15M_120ms_2sPause",
			durationSec:   300,
			baseRTT:       120 * time.Millisecond,
			sndbufCapSec:  1.0,
			quietStartSec: 5,
			capBPS:        func(int) float64 { return 15e6 },
			demandBPS: func(sec int) float64 {
				if sec < 5 {
					return 2e6
				}
				if (sec-5)%45 >= 43 {
					return 0
				}
				return 35e6
			},
		},
		{
			name:           "S8_MinorRwndJitter_15M_120ms",
			durationSec:    240,
			baseRTT:        120 * time.Millisecond,
			sndbufCapSec:   1.0,
			quietStartSec:  5,
			rwndSpikeEvery: 1,
			rwndSpikeUS:    10,
			capBPS:         func(int) float64 { return 15e6 },
			demandBPS: func(sec int) float64 {
				if sec < 5 {
					return 2e6
				}
				return 35e6
			},
		},
		{
			name:         "S9_Healthy_Uncongested_30M_100ms",
			durationSec:  180,
			baseRTT:      100 * time.Millisecond,
			sndbufCapSec: 1.0,
			capBPS:       func(int) float64 { return 30e6 },
			demandBPS:    func(int) float64 { return 15e6 },
		},
	}
}

func TestAutotuneClosedLoopEval(t *testing.T) {
	for _, sc := range evalScenarios() {
		_, uThru, uWait, uRTT := runClosedLoopSim(sc, false)
		res, sThru, sWait, sRTT := runClosedLoopSim(sc, true)

		start := sc.quietStartSec
		res.unshapedThruMbps = simMean(uThru[start:])
		res.shapedThruMbps = simMean(sThru[start:])
		if res.unshapedThruMbps > 0 {
			res.retentionPct = 100.0 * res.shapedThruMbps / res.unshapedThruMbps
		}
		res.unshapedWaitP50 = simPctile(uWait[start:], 50)
		res.unshapedWaitP95 = simPctile(uWait[start:], 95)
		res.shapedWaitP50 = simPctile(sWait[start:], 50)
		res.shapedWaitP95 = simPctile(sWait[start:], 95)
		res.unshapedRTTP95 = simPctile(uRTT[start:], 95)
		res.shapedRTTP95 = simPctile(sRTT[start:], 95)

		if sc.stepEventSec > 0 && sc.stepEventSec < len(sThru) {
			if sc.capBPS(sc.stepEventSec) > sc.capBPS(sc.stepEventSec-1) {
				target := 0.90 * simMean(uThru[sc.stepEventSec+5:])
				for i := sc.stepEventSec; i < len(sThru); i++ {
					if sThru[i] >= target {
						res.stepUpRecSec = i - sc.stepEventSec
						break
					}
				}
				res.postEventMetric = fmt.Sprintf("stepUpRecovery=%ds postThru=%.2f/%.2f Mbps",
					res.stepUpRecSec, simMean(sThru[sc.stepEventSec:]), simMean(uThru[sc.stepEventSec:]))
			} else {
				res.postDownWaitP95 = simPctile(sWait[sc.stepEventSec:], 95)
				res.postEventMetric = fmt.Sprintf("postStepDownWaitP95=%.0fms (unshaped=%.0fms) postThru=%.2f/%.2f Mbps",
					res.postDownWaitP95, simPctile(uWait[sc.stepEventSec:], 95), simMean(sThru[sc.stepEventSec:]), simMean(uThru[sc.stepEventSec:]))
			}
		}

		t.Logf("%-42s trial=%3ds verified=%3ds shaped=%5.1f%% hold=%5.1f%% ret=%5.1f%% waitP50=%4.0f->%4.0fms rttP95=%4.1f->%4.1fms withdraws=%d %v %s",
			res.name, res.firstTrialSec, res.firstVerifySec, res.shapedPct, res.holdPct,
			res.retentionPct, res.unshapedWaitP50, res.shapedWaitP50, res.unshapedRTTP95, res.shapedRTTP95,
			res.totalWithdraws, res.withdraws, res.postEventMetric)

		// Enforce the 5 optimization acceptance gates across all scenarios.
		switch sc.name {
		case "S9_Healthy_Uncongested_30M_100ms":
			if res.firstTrialSec != -1 {
				t.Fatalf("false trigger on healthy uncongested link at t=%ds", res.firstTrialSec)
			}
		case "S1_Steady_10M_150ms_600s_BusyStart":
			if res.firstVerifySec < 0 || res.firstVerifySec > 40 || res.totalWithdraws != 0 || res.retentionPct < 95.0 || res.shapedWaitP50 > 50 {
				t.Fatalf("S1 failed gate: %+v", res)
			}
		case "S2_Narrowband_3M_220ms_300s_HighRTT":
			if res.firstVerifySec < 0 || res.firstVerifySec > 40 || res.totalWithdraws != 0 || res.retentionPct < 95.0 || res.shapedWaitP50 > 50 {
				t.Fatalf("S2 failed gate: %+v", res)
			}
		case "S3_ModerateQueue_25M_120ms_BusyStart_350ms":
			if res.firstVerifySec < 0 || res.firstVerifySec > 40 || res.totalWithdraws != 0 || res.retentionPct < 95.0 || res.shapedWaitP50 > 50 {
				t.Fatalf("S3 failed gate: %+v", res)
			}
		case "S4_StepDown_20M_to_12M_150ms":
			if res.firstVerifySec < 0 || res.firstVerifySec > 40 || res.withdraws["ACK collapse"] != 0 || res.postDownWaitP95 > 1500 {
				t.Fatalf("S4 failed gate: %+v", res)
			}
		case "S5_StepUp_10M_to_22M_150ms":
			if res.firstVerifySec < 0 || res.firstVerifySec > 40 || res.stepUpRecSec < 0 || res.stepUpRecSec > 45 || res.totalWithdraws != 0 {
				t.Fatalf("S5 failed gate: %+v", res)
			}
		case "S6_LightLoss_0.8pct_10M_180ms":
			if res.firstVerifySec < 0 || res.firstVerifySec > 40 || res.totalWithdraws != 0 || res.retentionPct < 95.0 {
				t.Fatalf("S6 failed gate: %+v", res)
			}
		case "S7_DASH_Bursts_15M_120ms_2sPause":
			if res.firstVerifySec < 0 || res.firstVerifySec > 40 || res.withdraws["no TUN input"] != 0 || res.retentionPct < 95.0 {
				t.Fatalf("S7 failed gate: %+v", res)
			}
		case "S8_MinorRwndJitter_15M_120ms":
			if res.firstVerifySec < 0 || res.firstVerifySec > 40 || res.totalWithdraws != 0 || res.retentionPct < 95.0 {
				t.Fatalf("S8 failed gate: %+v", res)
			}
		}
	}
}

func TestAutotuneFairPlusPathEval(t *testing.T) {
	var e engine
	now := time.Unix(1_700_000_000, 0)
	var rootBytes uint64 = 1_000_000
	var tx1, tx2, ack1, ack2, sent1, sent2, out1, out2 uint64 = 100_000, 100_000, 110_000, 110_000, 110_000, 110_000, 110_000, 110_000
	var pkt1, pkt2 uint64 = 100, 100
	fairChanges, jitterChanges, pathActive := 0, 0, 0
	var prevFair1, prevPath1 uint64

	for sec := 0; sec < 60; sec++ {
		at := now.Add(time.Duration(sec) * time.Second)
		bg := uint64(50_000 + (sec%3)*2_500)
		d1, d2 := uint64(800_000), uint64(1_600_000)
		o1, o2 := d1*107/100, d2*107/100
		tx1 += d1
		tx2 += d2
		ack1 += o1
		ack2 += o2
		sent1 += o1
		sent2 += o2
		out1 += o1
		out2 += o2
		pkt1 += 600
		pkt2 += 1200
		rootBytes += o1 + o2 + bg

		makeRow := func(dev, acc string, idx int, tx, ack, sent, out, pkt, unsent uint64) reading {
			return reading{
				session: ocserv.AutoSession{
					Device: dev, Identity: "id-" + dev, Account: acc, Worker: "w-" + dev,
					Protocol: "tls", Index: idx, NativeKnown: true, BBR: true,
					Acked: ack, Sent: sent, Unsent: unsent, Segments: pkt, DataSegments: pkt,
					RTT: 150 * time.Millisecond, TCPAt: at,
					TCP: &ocserv.TCPInfo{BusyUS: uint64(sec) * 1e6},
				},
				sample: Sample{
					QueueStats: QueueStats{MTU: 1400, TinBytes: new(tx)},
					At:         at, TUNAt: at, QueueAt: at,
					RTT: 150 * time.Millisecond, Acked: ack, Sent: sent, Unsent: unsent, Segments: pkt,
					TX: tx, Dequeued: tx, Packets: pkt, Backlog: 2000,
					Queue: "cake/7f01:", Delay: 5 * time.Millisecond, Peak: 10 * time.Millisecond,
					QueueValid: true, DelayValid: true, exit: "wan-fixed",
				},
				outer: out,
				root:  outlet{identity: "wan/root", capacity: 2_500_000, bytes: rootBytes},
			}
		}

		st, _ := e.step(at, []reading{
			makeRow("vpns0", "v\x00u1", 10, tx1, ack1, sent1, out1, pkt1, 900_000),
			makeRow("vpns1", "v\x00u2", 11, tx2, ack2, sent2, out2, pkt2, 50_000),
		}, false)
		if sec > 5 {
			if st[0].FairBPS != prevFair1 && prevFair1 != 0 {
				fairChanges++
				if pathActive == 0 && st[0].PathBPS == 0 {
					jitterChanges++
				}
			}
			prevFair1 = st[0].FairBPS
			_ = prevPath1
			prevPath1 = st[0].PathBPS
			if st[0].PathBPS != 0 {
				pathActive++
			}
		}
	}
	t.Logf("S10_FairPlusPath: fairChanges=%d learnJitterChanges=%d pathActiveTicks=%d/54", fairChanges, jitterChanges, pathActive)
	if jitterChanges != 0 || pathActive < 30 {
		t.Fatalf("S10 fair+path hysteresis failed: learnJitterChanges=%d fairChanges=%d pathActive=%d", jitterChanges, fairChanges, pathActive)
	}
}

func BenchmarkControlStepSteady(b *testing.B) {
	var c Control
	s := controlStart()
	s.Queue = "cake/7f01:"
	c.Step(s)
	for range 12 {
		tickControl(&s, 1_000_000)
		s.Unsent = 300_000
		c.Step(s)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		tickControl(&s, 980_000)
		c.Step(s)
	}
}

func BenchmarkCountersConntrack10k(b *testing.B) {
	var sb strings.Builder
	for i := range 10000 {
		fmt.Fprintf(&sb, "ipv4     2 tcp      6 431999 ESTABLISHED src=192.0.2.10 dst=198.51.100.1 sport=%d dport=443 packets=100 bytes=120000 src=198.51.100.1 dst=192.0.2.10 sport=443 dport=%d packets=100 bytes=240000 [ASSURED] mark=0 use=1\n", 10000+i, 10000+i)
	}
	raw := sb.String()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = counters(raw)
	}
}

func BenchmarkCountersConntrack10kFiltered(b *testing.B) {
	var sb strings.Builder
	for i := range 10000 {
		fmt.Fprintf(&sb, "ipv4     2 tcp      6 431999 ESTABLISHED src=192.0.%d.%d dst=198.51.100.1 sport=%d dport=443 packets=100 bytes=120000 src=198.51.100.1 dst=192.0.%d.%d sport=443 dport=%d packets=100 bytes=240000 [ASSURED] mark=0 use=1\n",
			(i/250)%255, i%250+1, 10000+i%40000, (i/250)%255, i%250+1, 10000+i%40000)
	}
	raw := sb.String()
	want := map[string]struct{}{"192.0.0.1": {}, "192.0.0.2": {}}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = countersFor(raw, want)
	}
}
