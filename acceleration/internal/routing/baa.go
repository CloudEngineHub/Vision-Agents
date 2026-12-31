package routing

import "slices"

// unroutedVendors are the vendors hipaa_providers may name that serve no model: the ones of
// sandboxes, memory and knowledge bases, which are reached without a router.
var unroutedVendors = []string{"daytona", "mem0", "turbopuffer"}

// BAAs are the vendors the deployment has signed a business associate agreement with. A model
// of one is marked in the Config it was read with; this is for the vendors no router reaches.
type BAAs []string

// Cover reports whether vendor signed one.
func (b BAAs) Cover(vendor string) bool { return slices.Contains(b, vendor) }

// LoadBAAs reads the hipaa_providers of the config LoadConfig reads from path.
func LoadBAAs(path string) (BAAs, error) {
	raw, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	_, signed, err := parseFile(raw)
	return signed, err
}
