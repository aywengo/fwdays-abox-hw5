package kube

import (
	"fmt"
	"os"
	"path/filepath"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Options control how the Kubernetes REST config is loaded.
type Options struct {
	Kubeconfig string
	Context    string
	Master     string
	QPS        float32
	Burst      int
}

// Cluster describes the resolved connection, for startup logging.
type Cluster struct {
	Context    string
	Server     string
	Kubeconfig string
	InCluster  bool
}

// LoadRESTConfig builds a REST config from the local kubeconfig and selected
// context, using clientcmd.NewNonInteractiveDeferredLoadingClientConfig with
// ConfigOverrides.CurrentContext. It falls back to in-cluster config only when
// no kubeconfig file can be found. An explicit --kubeconfig path that is
// missing is an error, not a fallback.
func LoadRESTConfig(opts Options) (*rest.Config, Cluster, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if opts.Kubeconfig != "" {
		loadingRules.ExplicitPath = opts.Kubeconfig
	}

	path, found, err := resolveKubeconfig(loadingRules)
	if err != nil {
		return nil, Cluster{}, err
	}
	if !found {
		cfg, inErr := rest.InClusterConfig()
		if inErr != nil {
			return nil, Cluster{}, fmt.Errorf("no kubeconfig found and in-cluster config is unavailable: %w", inErr)
		}
		applyRateLimits(cfg, opts)
		return cfg, Cluster{Server: cfg.Host, InCluster: true}, nil
	}

	overrides := &clientcmd.ConfigOverrides{}
	if opts.Context != "" {
		overrides.CurrentContext = opts.Context
	}
	if opts.Master != "" {
		overrides.ClusterInfo.Server = opts.Master
	}

	clientConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)
	cfg, err := clientConfig.ClientConfig()
	if err != nil {
		return nil, Cluster{}, fmt.Errorf("loading kubeconfig: %w", err)
	}
	applyRateLimits(cfg, opts)

	info := Cluster{Kubeconfig: path, Server: cfg.Host, Context: opts.Context}
	if info.Context == "" {
		raw, rawErr := clientConfig.RawConfig()
		if rawErr != nil {
			return nil, Cluster{}, fmt.Errorf("reading kubeconfig: %w", rawErr)
		}
		info.Context = raw.CurrentContext
	}
	return cfg, info, nil
}

// NewClientset builds a typed clientset from a REST config.
func NewClientset(cfg *rest.Config) (kubernetes.Interface, error) {
	if cfg.UserAgent == "" {
		cfg.UserAgent = "alwayson"
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating kubernetes client: %w", err)
	}
	return cs, nil
}

func applyRateLimits(cfg *rest.Config, opts Options) {
	if opts.QPS > 0 {
		cfg.QPS = opts.QPS
	}
	if opts.Burst > 0 {
		cfg.Burst = opts.Burst
	}
}

// resolveKubeconfig reports the path that would be used and whether a file exists
// there. When KUBECONFIG is a list, the first existing path wins (matching
// clientcmd's merge rules for presence).
func resolveKubeconfig(rules *clientcmd.ClientConfigLoadingRules) (string, bool, error) {
	if rules.ExplicitPath != "" {
		_, err := os.Stat(rules.ExplicitPath)
		if err == nil {
			return rules.ExplicitPath, true, nil
		}
		if os.IsNotExist(err) {
			return rules.ExplicitPath, false, fmt.Errorf("kubeconfig %q not found", rules.ExplicitPath)
		}
		return rules.ExplicitPath, false, fmt.Errorf("stat kubeconfig %q: %w", rules.ExplicitPath, err)
	}

	if env := os.Getenv(clientcmd.RecommendedConfigPathEnvVar); env != "" {
		for _, p := range filepath.SplitList(env) {
			if p == "" {
				continue
			}
			if _, err := os.Stat(p); err == nil {
				return p, true, nil
			}
		}
		return env, false, nil
	}

	path := clientcmd.RecommendedHomeFile
	if _, err := os.Stat(path); err == nil {
		return path, true, nil
	}
	return path, false, nil
}
