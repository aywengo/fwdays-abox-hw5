package version

import "runtime"

// These are set via -ldflags at build time.
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildDate = "unknown"
)

// Info is the payload returned by the MCP get_version tool.
type Info struct {
	Version     string `json:"version"`
	Commit      string `json:"commit"`
	BuildDate   string `json:"buildDate"`
	GoVersion   string `json:"goVersion"`
	KubeContext string `json:"kubeContext,omitempty"`
	APIServer   string `json:"apiServer,omitempty"`
}

// Current returns build metadata, optionally including cluster identity.
func Current(kubeContext, apiServer string) Info {
	return Info{
		Version:     Version,
		Commit:      Commit,
		BuildDate:   BuildDate,
		GoVersion:   runtime.Version(),
		KubeContext: kubeContext,
		APIServer:   apiServer,
	}
}
