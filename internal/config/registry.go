package config

// RegistryConfig is where images go: a registry URL and an owner
// (namespace/org/user, required). Tags are "<url>/<owner>/<name>:<tag>", or
// "<owner>/<name>:<tag>" when URL is empty (Docker Hub).
type RegistryConfig struct {
	URL   string `yaml:"url,omitempty"`
	Owner string `yaml:"owner,omitempty"`
}

// Repository returns "<url>/<owner>/<name>" (or "<owner>/<name>" when URL is
// empty).
func (r RegistryConfig) Repository(name string) string {
	repo := name
	if r.Owner != "" {
		repo = r.Owner + "/" + name
	}
	if r.URL != "" {
		return r.URL + "/" + repo
	}
	return repo
}

// Tag is the image tag: "<repo>:<version>" (the multi-arch manifest tag).
func (r RegistryConfig) Tag(name, version string) string {
	return r.Repository(name) + ":" + version
}
