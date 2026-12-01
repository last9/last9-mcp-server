package models

import "fmt"

// WithRegion returns a config using region when an override is provided.
func (c Config) WithRegion(region string) Config {
	if region != "" {
		c.Region = region
	}
	return c
}

// ResolveRegion returns a config backed by the single datasource for region.
func (c Config) ResolveRegion(region string) (Config, error) {
	if region == "" || region == c.Region {
		return c.WithRegion(region), nil
	}
	var match *DatasourceInfo
	for i := range c.Datasources {
		if c.Datasources[i].Region != region {
			continue
		}
		if match != nil {
			return Config{}, fmt.Errorf("multiple datasources found for region %q", region)
		}
		match = &c.Datasources[i]
	}
	if match == nil {
		return Config{}, fmt.Errorf("no datasource found for region %q", region)
	}
	c.Region = match.Region
	c.DatasourceName = match.Name
	c.PrometheusReadURL = match.ReadURL
	c.PrometheusUsername = match.Username
	c.PrometheusPassword = match.Password
	c.ClusterID = match.ClusterID
	return c, nil
}
