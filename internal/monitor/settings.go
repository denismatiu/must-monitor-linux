package monitor

import "slices"

// Settings are user settings. JSON names match the "settings" object of the Android app's backup.
type Settings struct {
	TgToken   string `json:"tgToken"`
	TgChatId  string `json:"tgChatId"`
	TgEnabled bool   `json:"tgEnabled"`
	TgLang    string `json:"tgLang"` // language of Telegram messages: uk / en
	// 1 = positive register value means charging, -1 = negative does, 0 = auto
	BatterySignManual  int `json:"batterySignManual"`
	BatterySignLearned int `json:"batterySignLearned"`
	BatteryWh          int `json:"batteryWh"`
	// voltage at which a battery that no longer takes current counts as 100%
	BatteryFullVolts float64 `json:"batteryFullVolts"`
	// "phone" is the device running the app: here, a laptop's own battery
	PhoneLowAlert        bool `json:"phoneLowAlert"`
	PhoneLowPercent      int  `json:"phoneLowPercent"`
	InverterOfflineAlert bool `json:"inverterOfflineAlert"`
	// not in the Android app:
	FaultAlert             bool `json:"faultAlert"`
	BatteryLowAlert        bool `json:"batteryLowAlert"` // the inverter's battery, during an outage
	BatteryLowPercent      int  `json:"batteryLowPercent"`
	BatteryCriticalPercent int  `json:"batteryCriticalPercent"`
	FloatAlert             bool `json:"floatAlert"` // a full battery is not switched to float
	FloatAlertHours        int  `json:"floatAlertHours"`
	CpuHotAlert            bool `json:"cpuHotAlert"` // the computer running the program overheats
	// planned outages, read from a public Telegram channel
	PlanChannel     string `json:"planChannel"`
	PlanQueue       string `json:"planQueue"`
	PlanAlert       bool   `json:"planAlert"`       // a new or changed schedule
	PlanWarnMinutes int    `json:"planWarnMinutes"` // before an outage, 0 = no
	Theme           string `json:"theme"`
}

func defaultSettings() Settings {
	return Settings{
		TgEnabled: true, TgLang: "uk", BatteryWh: 3000, BatteryFullVolts: 27.0,
		PhoneLowPercent: 10, InverterOfflineAlert: true, FaultAlert: true, Theme: "off",
		BatteryLowAlert: true, BatteryLowPercent: defaultLowPct, BatteryCriticalPercent: defaultCritPct, FloatAlertHours: defaultFloatHour,
		CpuHotAlert: true, PlanAlert: true, PlanWarnMinutes: defaultPlanWarn,
	}
}

var themes = []string{"off", "light", "auto", "xmas", "halloween", "kawaii", "portal"}

func validTheme(s string) bool         { return slices.Contains(themes, s) }
func validLang(s string) bool          { return s == "uk" || s == "en" }
func validSign(n int) bool             { return n >= -1 && n <= 1 }
func validWh(n int) bool               { return n >= 100 && n <= 100_000 }
func validFullVolts(v float64) bool    { return v >= 10 && v <= 70 }
func validFloatHours(n int) bool       { return n >= 1 && n <= 48 }
func validLowPercent(n int) bool       { return n >= 1 && n <= 90 }
func (s Settings) telegramReady() bool { return s.TgEnabled && s.TgToken != "" && s.TgChatId != "" }

// chargeSign is the effective sign; until learned, negative = charging (observed on HBP18).
func (s Settings) chargeSign() int {
	if s.BatterySignManual != 0 {
		return s.BatterySignManual
	}
	if s.BatterySignLearned != 0 {
		return s.BatterySignLearned
	}
	return -1
}

// msg picks the text in the language of Telegram messages.
func (s Settings) msg(uk, en string) string { return pick(s.TgLang, uk, en) }

func pick(lang, uk, en string) string {
	if lang == "en" {
		return en
	}
	return uk
}

// Persisted is internal state that must survive restarts.
type Persisted struct {
	SocEnergy   *float64 `json:"socEnergy,omitempty"`
	SocEnergyTs int64    `json:"socEnergyTs,omitempty"`
	GridOn      *bool    `json:"gridOn,omitempty"`
	GridSince   int64    `json:"gridSince,omitempty"`
	// last time the grid state was actually observed (saved about once a minute)
	GridLastSeen  int64 `json:"gridLastSeen,omitempty"`
	ClockLastGood int64 `json:"clockLastGood,omitempty"`
	LowLevel      int   `json:"lowLevel,omitempty"`     // low battery alerts already sent in this outage
	FloatAlertAt  int64 `json:"floatAlertAt,omitempty"` // last alert
	// journal of inverter faults, oldest first; replaced as a whole, never modified in place
	Faults []FaultEvent `json:"faults,omitempty"`
}
