package models

// WithRegion returns a config using region when an override is provided.
func (c Config) WithRegion(region string) Config {
	if region != "" {
		c.Region = region
	}
	return c
}
