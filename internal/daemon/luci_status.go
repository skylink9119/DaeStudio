// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"net/http"
	"runtime"
	"time"
)

// LuCIStatus is a read-only snapshot that the rpcd bridge can build in a
// short-lived helper process. It intentionally avoids the live Manager state,
// which only exists inside the panel server process.
type LuCIStatus struct {
	PanelVersion   string       `json:"panelVersion"`
	OS             string       `json:"os"`
	Arch           string       `json:"arch"`
	Kernel         string       `json:"kernel"`
	OpenWrt        bool         `json:"openwrt"`
	MockMode       bool         `json:"mockMode"`
	DaeInstalled   bool         `json:"daeInstalled"`
	DaeVersion     string       `json:"daeVersion,omitempty"`
	ReadyForDae    bool         `json:"readyForDae"`
	CoreRunning    bool         `json:"coreRunning"`
	CorePID        int          `json:"corePid,omitempty"`
	PanelHealthy   bool         `json:"panelHealthy"`
	ConfigPath     string       `json:"configPath,omitempty"`
	Checks         []CheckItem  `json:"checks"`
	Logs           []LogEntry   `json:"logs"`
}

// LuCIStatusForRPC assembles a best-effort status snapshot from process and
// filesystem information. Every failure degrades to a zero/empty field rather
// than aborting, so the LuCI page always renders.
func LuCIStatusForRPC(configPath string) LuCIStatus {
	st := LuCIStatus{
		PanelVersion: PanelVersion,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		ConfigPath:   configPath,
		OpenWrt:      isOpenWrtHost(),
		Logs:         CoreLogTail(),
	}

	doctor := RunSystemDoctor("dae", false)
	st.Kernel = doctor.Kernel
	st.MockMode = doctor.MockMode
	st.ReadyForDae = doctor.ReadyForDae
	st.DaeInstalled = doctor.DaeBinaryFound
	st.DaeVersion = doctor.DaeVersion
	st.Checks = doctor.Checks

	pid := detectDaePID()
	st.CorePID = pid
	st.CoreRunning = pid > 0

	// The panel exposes /api/v1/panel/version without authentication. A local
	// loopback probe tells the LuCI page whether the web UI is listening.
	st.PanelHealthy = probeLocalPanel()

	if st.Logs == nil {
		st.Logs = []LogEntry{}
	}
	if st.Checks == nil {
		st.Checks = []CheckItem{}
	}
	return st
}

// probeLocalPanel checks whether daed-next is answering on the loopback
// interface. A short timeout keeps rpcd calls snappy.
func probeLocalPanel() bool {
	client := &http.Client{Timeout: 1200 * time.Millisecond}
	resp, err := client.Get("http://127.0.0.1:2023/api/v1/panel/version")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
