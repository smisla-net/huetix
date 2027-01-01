package releaseinfo

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

const (
	maxManifest   = 128 * 1024
	maxConfig     = 256 * 1024
	manifestType  = "application/vnd.oci.image.manifest.v1+json"
	configType    = "application/vnd.oci.image.config.v1+json"
	layerType     = "application/vnd.oci.image.layer.v1.tar"
	revisionLabel = "org.opencontainers.image.revision"
	runtimeEnv    = "HUETIX_RUNTIME_MODE"
)

// matchOCI verifies the exact OCI platform manifest and its exact referenced
// config. This is not a tar extractor or a verification of layer bytes,
// a pulled image's current runtime overrides, or any deployed container.
func matchOCI(image Image, mf, cfg []byte) bool {
	if len(mf) == 0 || len(mf) > maxManifest || len(cfg) == 0 || len(cfg) > maxConfig {
		return false
	}
	manifest, config := bytes.Clone(mf), bytes.Clone(cfg)
	if image.ManifestDigest != contentDigest(manifest) || image.ConfigDigest != contentDigest(config) {
		return false
	}
	m := object(manifest)
	if m == nil || string(m["schemaVersion"]) != "2" || fieldString(m, "mediaType") != manifestType ||
		m["artifactType"] != nil || m["subject"] != nil {
		return false
	}
	configDesc := object(m["config"])
	if configDesc == nil || configDesc["urls"] != nil || configDesc["data"] != nil ||
		fieldString(configDesc, "mediaType") != configType ||
		fieldString(configDesc, "digest") != image.ConfigDigest {
		return false
	}
	var size int
	if json.Unmarshal(configDesc["size"], &size) != nil || size != len(config) {
		return false
	}
	var layers []json.RawMessage
	if json.Unmarshal(m["layers"], &layers) != nil || len(layers) == 0 || len(layers) > 128 {
		return false
	}
	for _, layer := range layers {
		l := object(layer)
		mt := fieldString(l, "mediaType")
		var n int64
		if l == nil || l["urls"] != nil || l["data"] != nil ||
			(mt != layerType && mt != layerType+"+gzip" && mt != layerType+"+zstd") ||
			!digestValid(fieldString(l, "digest")) || json.Unmarshal(l["size"], &n) != nil || n <= 0 {
			return false
		}
	}
	c := object(config)
	if c == nil || fieldString(c, "os") != "linux" || fieldString(c, "architecture") != "amd64" ||
		c["variant"] != nil {
		return false
	}
	root := object(c["rootfs"])
	var diff []string
	if fieldString(root, "type") != "layers" ||
		json.Unmarshal(root["diff_ids"], &diff) != nil || len(diff) != len(layers) {
		return false
	}
	for _, d := range diff {
		if !digestValid(d) {
			return false
		}
	}
	settings := object(c["config"])
	if settings == nil || fieldString(settings, "User") != "10001:10001" ||
		fieldString(object(settings["Labels"]), revisionLabel) != image.BuildID ||
		!oneArg(settings["Entrypoint"], "/usr/local/bin/huetix") ||
		!oneArg(settings["Cmd"], "start") {
		return false
	}
	var env []string
	if json.Unmarshal(settings["Env"], &env) != nil || len(env) == 0 || len(env) > 256 {
		return false
	}
	runtime := false
	for _, item := range env {
		key, _, ok := strings.Cut(item, "=")
		if !ok || key == "" {
			return false
		}
		if key == runtimeEnv {
			if runtime || item != runtimeEnv+"=gateway" {
				return false
			}
			runtime = true
		}
	}
	return runtime
}

// Check uniqueness at every object whose fields influence admission. Unlike
// unmarshalling directly into a struct, this never accepts duplicate fields
// or alternate case as the expected OCI field name. Unknown keys at these
// objects are not consulted. The entire raw object is digest-bound already.
func object(raw []byte) map[string]json.RawMessage {
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil
	}
	m := make(map[string]json.RawMessage)
	keys := make(map[string]bool)
	for d.More() {
		what, err := d.Token()
		k, ok := what.(string)
		folded := strings.ToLower(k)
		if err != nil || !ok || k == "" || keys[folded] || len(m) >= 256 {
			return nil
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return nil
		}
		keys[folded] = true
		m[k] = v
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return nil
	}
	if _, err := d.Token(); err != io.EOF {
		return nil
	}
	return m
}

func fieldString(m map[string]json.RawMessage, k string) string {
	var s string
	if json.Unmarshal(m[k], &s) != nil {
		return ""
	}
	return s
}

func oneArg(raw json.RawMessage, want string) bool {
	var args []string
	return json.Unmarshal(raw, &args) == nil && len(args) == 1 && args[0] == want
}
