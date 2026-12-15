package routines

type Config struct {
	Routines   uint
	BufferSize uint
	Depth      uint
}

func ConfigFromBudget(routines uint, budget uint, buffer_size uint) *Config {
	routines = max(routines, 1)
	buffer_size = max(buffer_size, 1)
	if routines == 1 {
		return &Config{Routines: 1, BufferSize: buffer_size}
	}
	const min_buffer uint = 32 * 1024
	staging := budget / 2
	buffer_size = max(buffer_size, min_buffer)
	for buffer_size > min_buffer && staging/buffer_size < 2 {
		buffer_size = max(min_buffer, buffer_size/2)
	}
	depth := min(staging/buffer_size, 8)
	if depth < 2 {
		return &Config{Routines: 1, BufferSize: buffer_size}
	}
	return &Config{Routines: routines, BufferSize: buffer_size, Depth: depth}
}

func DefaultConfig() *Config {
	return DefaultOptions().Config(256 * 1024)
}

func (c *Config) IsAsync() bool {
	return c != nil && c.Routines > 1 && c.Depth > 0
}
