package bed

import (
	"github.com/forrestthomas/careenage/internal/substrate"
	kindsub "github.com/forrestthomas/careenage/internal/substrate/kind"
)

// kindSubstrate is split out so the import of the kind package stays in one
// place and bed.go stays free of substrate-specific imports.
func kindSubstrate(kubeconfigDir string) substrate.Substrate {
	return kindsub.New(kubeconfigDir)
}
