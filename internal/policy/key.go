package policy

import "strings"

type resourceKey struct {
	channel  string
	resource string
}

func makeResourceKey(channel, resource string) resourceKey {
	return resourceKey{
		channel:  strings.ToLower(strings.TrimSpace(channel)),
		resource: strings.ToLower(strings.TrimSpace(resource)),
	}
}
