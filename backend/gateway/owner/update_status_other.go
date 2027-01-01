//go:build !linux

package owner

// Local descriptor-bound release evidence requires Linux.
func CommissionedUpdateStatus(identity, _ string, _ uint32) *UpdateStatusSelection {
	if identity == "" {
		return nil
	}
	return &UpdateStatusSelection{}
}
