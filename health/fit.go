package main

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/profile/untyped/mesgnum"
	"github.com/muktihari/fit/proto"
)

// point is one sample: unix seconds (UTC) and a value.
type point struct {
	T int64
	V float64
}

// Series a FIT file can contribute to. Gauges are stored as read.
const (
	mHeartRate    = "heart_rate"     // bpm, about one a minute
	mRestingHR    = "resting_hr"     // bpm, the watch's 7-day figure (the one Garmin shows per day)
	mRestingHRDay = "resting_hr_day" // bpm, today only, moves through the day
	mStress       = "stress"         // 0..100
	mBodyBattery  = "body_battery"   // 0..100
	mRespiration  = "respiration"    // breaths/min
	mSpO2         = "spo2"           // %
	mHRV          = "hrv"            // ms, 5-minute values while asleep
	// Day counters: the watch reports a running total since local
	// midnight per activity type; assemble turns them into increments.
	mSteps      = "steps"
	mDistance   = "distance"    // m
	mActiveKcal = "active_kcal" // kcal
)

// counterKey names one running total: the watch keeps a separate one
// for each activity type (walking, running, …).
type counterKey struct {
	metric   string
	activity typedef.ActivityType
}

// sleepSeg is a stretch of one sleep level. The watch stamps a level
// with the time the stretch ENDS — checked against Garmin's own
// per-night totals, which only add up that way.
type sleepSeg struct {
	End   int64
	Level typedef.SleepLevel
}

// night is one sleep file: the window, the levels, Garmin's scores.
type night struct {
	Start, End int64 // 0 when the file has no start/stop event
	Segs       []sleepSeg
	Scores     map[string]float64 // nil when the file carries no assessment
}

type hrvSummary struct {
	T      int64
	Status string
	Vals   map[string]float64 // weekly_avg, last_night_avg, …; a missing key is a value the watch did not have
}

type activity struct {
	Start                      int64
	Sport, SubSport, Name      string
	Elapsed, Timer             float64 // s
	Distance                   float64 // m
	AvgSpeed                   float64 // m/s
	AvgHR, MaxHR, Kcal, Ascent int     // 0 = not recorded
}

// decoded is everything this scope reads out of one FIT file. It is a
// pure function of the file's bytes, so it is computed once per stored
// file and never invalidated.
type decoded struct {
	series   map[string][]point
	counters map[counterKey][]point
	night    *night
	hrv      []hrvSummary
	acts     []activity
}

// Garmin's sleep window event; not in the public profile.
const eventSleep = 74

// Body Battery rides on the stress message as field 3, outside the
// public profile (Gadgetbridge names it body_energy).
const stressFieldBodyBattery = 3

func unix(fit uint32) int64 { return datetime.ToTime(fit).Unix() }

// intOf reads an integer field of any width.
func intOf(v proto.Value) (int64, bool) {
	switch v.Type() {
	case proto.TypeInt8:
		if x := v.Int8(); x != basetype.Sint8Invalid {
			return int64(x), true
		}
	case proto.TypeUint8:
		if x := v.Uint8(); x != basetype.Uint8Invalid {
			return int64(x), true
		}
	case proto.TypeInt16:
		if x := v.Int16(); x != basetype.Sint16Invalid {
			return int64(x), true
		}
	case proto.TypeUint16:
		if x := v.Uint16(); x != basetype.Uint16Invalid {
			return int64(x), true
		}
	}
	return 0, false
}

func setIf(m map[string]float64, key string, v float64) {
	if !math.IsNaN(v) {
		m[key] = v
	}
}

func score(m map[string]float64, key string, v uint8) {
	if v != basetype.Uint8Invalid {
		m[key] = float64(v)
	}
}

// decodeFIT reads one FIT file. A file with nothing this scope charts
// (settings, metrics files with only undocumented messages) decodes to
// an empty value, which is not an error.
func decodeFIT(b []byte) (d *decoded, err error) {
	// The decoder is a dependency reading bytes a watch wrote; a panic
	// in it must cost one file, not the read side.
	defer func() {
		if r := recover(); r != nil {
			d, err = nil, fmt.Errorf("decoder panic: %v", r)
		}
	}()
	d = &decoded{series: map[string][]point{}, counters: map[counterKey][]point{}}
	add := func(metric string, t int64, v float64) {
		d.series[metric] = append(d.series[metric], point{t, v})
	}
	var (
		n      night
		scores map[string]float64
		// The last full timestamp a monitoring message carried. Most
		// monitoring messages only carry its low 16 bits.
		last uint32
	)
	dec := decoder.New(bytes.NewReader(b))
	any := false
	for dec.Next() {
		fit, derr := dec.Decode()
		if derr != nil {
			return nil, derr
		}
		any = true
		for i := range fit.Messages {
			mesg := &fit.Messages[i]
			switch mesg.Num {
			case mesgnum.Monitoring:
				m := mesgdef.NewMonitoring(mesg)
				if !m.Timestamp.IsZero() {
					last = datetime.ToUint32(m.Timestamp)
				}
				if last == 0 {
					continue
				}
				if m.Timestamp16 != basetype.Uint16Invalid {
					last += uint32(m.Timestamp16 - uint16(last)) // wraps in 16 bits
				}
				t := unix(last)
				if m.HeartRate != basetype.Uint8Invalid && m.HeartRate != 0 {
					add(mHeartRate, t, float64(m.HeartRate))
				}
				if m.ActivityType == typedef.ActivityTypeInvalid {
					continue
				}
				count := func(metric string, v float64) {
					k := counterKey{metric, m.ActivityType}
					d.counters[k] = append(d.counters[k], point{t, v})
				}
				// For walking and running the raw cycles field counts
				// steps (the profile's `steps` subfield, scale 1).
				if m.Cycles != basetype.Uint32Invalid &&
					(m.ActivityType == typedef.ActivityTypeWalking || m.ActivityType == typedef.ActivityTypeRunning) {
					count(mSteps, float64(m.Cycles))
				}
				if m.Distance != basetype.Uint32Invalid {
					count(mDistance, m.DistanceScaled())
				}
				if m.ActiveCalories != basetype.Uint16Invalid {
					count(mActiveKcal, float64(m.ActiveCalories))
				}
			case mesgnum.MonitoringHrData:
				m := mesgdef.NewMonitoringHrData(mesg)
				if m.Timestamp.IsZero() {
					continue
				}
				if m.RestingHeartRate != basetype.Uint8Invalid && m.RestingHeartRate != 0 {
					add(mRestingHR, m.Timestamp.Unix(), float64(m.RestingHeartRate))
				}
				if m.CurrentDayRestingHeartRate != basetype.Uint8Invalid && m.CurrentDayRestingHeartRate != 0 {
					add(mRestingHRDay, m.Timestamp.Unix(), float64(m.CurrentDayRestingHeartRate))
				}
			case mesgnum.StressLevel:
				m := mesgdef.NewStressLevel(mesg)
				if m.StressLevelTime.IsZero() {
					continue
				}
				// Negative values are the watch's reasons for having
				// no reading (off wrist, moving, …).
				if v := m.StressLevelValue; v >= 0 && v <= 100 {
					add(mStress, m.StressLevelTime.Unix(), float64(v))
				}
				if bb, ok := intOf(mesg.FieldValueByNum(stressFieldBodyBattery)); ok && bb >= 0 && bb <= 100 {
					add(mBodyBattery, m.StressLevelTime.Unix(), float64(bb))
				}
			case mesgnum.RespirationRate:
				m := mesgdef.NewRespirationRate(mesg)
				if v := m.RespirationRateScaled(); !m.Timestamp.IsZero() && v > 0 && v < 100 {
					add(mRespiration, m.Timestamp.Unix(), v)
				}
			case mesgnum.Spo2Data:
				m := mesgdef.NewSpo2Data(mesg)
				if v := m.ReadingSpo2; !m.Timestamp.IsZero() && v > 0 && v <= 100 {
					add(mSpO2, m.Timestamp.Unix(), float64(v))
				}
			case mesgnum.HrvValue:
				m := mesgdef.NewHrvValue(mesg)
				if v := m.ValueScaled(); !m.Timestamp.IsZero() && v > 0 {
					add(mHRV, m.Timestamp.Unix(), v)
				}
			case mesgnum.HrvStatusSummary:
				m := mesgdef.NewHrvStatusSummary(mesg)
				if m.Timestamp.IsZero() {
					continue
				}
				h := hrvSummary{T: m.Timestamp.Unix(), Vals: map[string]float64{}}
				if m.Status != typedef.HrvStatusInvalid {
					h.Status = m.Status.String()
				}
				setIf(h.Vals, "weekly_avg", m.WeeklyAverageScaled())
				setIf(h.Vals, "last_night_avg", m.LastNightAverageScaled())
				setIf(h.Vals, "last_night_5min_high", m.LastNight5MinHighScaled())
				setIf(h.Vals, "baseline_low_upper", m.BaselineLowUpperScaled())
				setIf(h.Vals, "baseline_balanced_lower", m.BaselineBalancedLowerScaled())
				setIf(h.Vals, "baseline_balanced_upper", m.BaselineBalancedUpperScaled())
				d.hrv = append(d.hrv, h)
			case mesgnum.Event:
				m := mesgdef.NewEvent(mesg)
				if m.Event != eventSleep || m.Timestamp.IsZero() {
					continue
				}
				switch m.EventType {
				case typedef.EventTypeStart:
					if n.Start == 0 {
						n.Start = m.Timestamp.Unix()
					}
				case typedef.EventTypeStop:
					n.End = m.Timestamp.Unix()
				}
			case mesgnum.SleepLevel:
				m := mesgdef.NewSleepLevel(mesg)
				if m.Timestamp.IsZero() || m.SleepLevel == typedef.SleepLevelInvalid {
					continue
				}
				n.Segs = append(n.Segs, sleepSeg{m.Timestamp.Unix(), m.SleepLevel})
			case mesgnum.SleepAssessment:
				m := mesgdef.NewSleepAssessment(mesg)
				scores = map[string]float64{}
				score(scores, "score", m.OverallSleepScore)
				score(scores, "quality_score", m.SleepQualityScore)
				score(scores, "duration_score", m.SleepDurationScore)
				score(scores, "recovery_score", m.SleepRecoveryScore)
				score(scores, "deep_score", m.DeepSleepScore)
				score(scores, "light_score", m.LightSleepScore)
				score(scores, "rem_score", m.RemSleepScore)
				score(scores, "awake_time_score", m.AwakeTimeScore)
				score(scores, "restlessness_score", m.SleepRestlessnessScore)
				score(scores, "awakenings", m.AwakeningsCount)
				setIf(scores, "avg_stress", m.AverageStressDuringSleepScaled())
			case mesgnum.Session:
				m := mesgdef.NewSession(mesg)
				if m.StartTime.IsZero() {
					continue
				}
				a := activity{Start: m.StartTime.Unix(), Sport: m.Sport.String(), SubSport: m.SubSport.String(), Name: m.SportProfileName}
				setF := func(dst *float64, v float64) {
					if !math.IsNaN(v) {
						*dst = v
					}
				}
				setF(&a.Elapsed, m.TotalElapsedTimeScaled())
				setF(&a.Timer, m.TotalTimerTimeScaled())
				setF(&a.Distance, m.TotalDistanceScaled())
				setF(&a.AvgSpeed, m.EnhancedAvgSpeedScaled())
				if m.AvgHeartRate != basetype.Uint8Invalid {
					a.AvgHR = int(m.AvgHeartRate)
				}
				if m.MaxHeartRate != basetype.Uint8Invalid {
					a.MaxHR = int(m.MaxHeartRate)
				}
				if m.TotalCalories != basetype.Uint16Invalid {
					a.Kcal = int(m.TotalCalories)
				}
				if m.TotalAscent != basetype.Uint16Invalid {
					a.Ascent = int(m.TotalAscent)
				}
				d.acts = append(d.acts, a)
			}
		}
	}
	if !any {
		return nil, errors.New("no FIT data")
	}
	if len(n.Segs) > 0 {
		n.Scores = scores
		d.night = &n
	}
	return d, nil
}
