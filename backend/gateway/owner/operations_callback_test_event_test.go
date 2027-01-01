package owner

import "testing"

func TestSDKIsolatedTestEvent(t *testing.T) {
	for _, path := range []string{sdkV1Path, sdkV2Path} {
		t.Run(path, func(t *testing.T) {
			one, err := verifySDKTestEvent(path)
			if err != nil {
				t.Fatal(err)
			}
			two, err := verifySDKTestEvent(path)
			if err != nil {
				t.Fatal(err)
			}
			if !one.SignatureVerified || !one.ExactReplay || one.SimulatedFulfillments != 1 || len(one.Fingerprint) != 64 || one.Fingerprint == two.Fingerprint {
				t.Fatal("incorrect isolated verification", one, two)
			}
		})
	}
	if _, err := verifySDKTestEvent("unknown"); err == nil {
		t.Fatal("unknown profile accepted")
	}
}
