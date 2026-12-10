package overlay

// SetFault lets a test fail an install at a chosen point of a chosen path.
func (in *Installer) SetFault(f func(point, path string) error) { in.fault = f }
