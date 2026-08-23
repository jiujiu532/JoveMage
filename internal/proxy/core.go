package proxy

func NewCore() *Core {
	registry := NewGroupRegistry()
	health := NewHealthTracker(HealthConfig{})
	selector := NewSelector(health, nil)
	resolver := NewResolver(registry, selector)
	leases := NewLeaseManager(resolver, nil)
	return &Core{
		Registry: registry,
		Health:   health,
		Selector: selector,
		Resolver: resolver,
		Leases:   leases,
	}
}

// Core 把渠道无关的 Proxy 组件绑在一起。不接 HTTP、不写 config/data。
type Core struct {
	Registry *GroupRegistry
	Health   *HealthTracker
	Selector *Selector
	Resolver *Resolver
	Leases   *LeaseManager
}
