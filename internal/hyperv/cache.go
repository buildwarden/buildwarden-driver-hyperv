package hyperv

import (
	"path/filepath"

	"github.com/buildwarden/buildwarden/driver"
)

// store is the driver's cache directory, its own: the image store and the
// background refresh's files. It is resolved once per command from the
// settings and passed on as a value; nothing reads it from the environment.
//
//	<cache>\
//	  images\
//	    index.json                        the manifest
//	    layers.json                       the kit's layer-hash cache
//	    <base file as its URL names it>   a downloaded base, <file>.sha256 beside it
//	    prepared\
//	      <name>-<UTC stamp>.vhdx|.vhd    prepared layers
//	      work-*\                         one, for the length of a prepare
//	  prepare-request.json, prepare-result.json, prepare.log
type store struct {
	dir string
	// source says where dir came from, for doctor: "default" or the key.
	source string
}

// cacheKey is the key that names the cache directory.
const cacheKey = "[driver.hyperv] cache_dir"

// storeOf resolves the cache directory: [driver.hyperv] cache_dir, an
// absolute path, else <the user's cache directory>\buildwarden\hyperv. An
// empty value in the file is read as not set. No other directory is tried:
// a relative value, and no user cache directory with the key not set, each
// refuse.
func (d *Driver) storeOf(set driver.Settings) (store, error) {
	if v, ok := set.String("cache-dir"); ok && v != "" {
		if !filepath.IsAbs(v) {
			return store{}, driver.Fixable("set "+cacheKey+" to an absolute path",
				"%s = %q is not an absolute path", cacheKey,
				driver.EscapeOutside(v))
		}
		return store{dir: filepath.Clean(v), source: cacheKey}, nil
	}
	base, err := d.userCacheDir()
	if err != nil {
		return store{}, driver.Fixable("set "+cacheKey,
			"cannot find the user's cache directory (%v)", err)
	}
	return store{dir: filepath.Join(base, "buildwarden", "hyperv"), source: "default"}, nil
}

// cacheVisibleFix is the remedy for a store Hyper-V cannot see.
const cacheVisibleFix = "set " + cacheKey + " to a folder outside AppData and " +
	"prepare again, or run from a terminal that is not started by a packaged app"
