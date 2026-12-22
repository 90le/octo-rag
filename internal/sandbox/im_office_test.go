package sandbox

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOfficeProbeReport(t *testing.T) {
	raw := `{"platform":"linux-amd64","capabilities":{"command/python3":"v3.12.0"},"checks":{"office-v1":false,"spreadsheet-v1":true,"render-v1":false},"failure":"missing_font"}`
	report, err := parseOfficeReport(raw)
	require.NoError(t, err)
	require.Equal(t, "missing_font", report.Failure)
	for _, invalid := range []string{"", strings.Repeat("a", 16385), strings.Replace(raw, "missing_font", "", 1), strings.Replace(raw, "missing_font", "sensitive diagnostic", 1), strings.Replace(raw, "office-v1", "run-script", 1), strings.Replace(raw, "command/python3", "env/private", 1), strings.Replace(raw, "v3.12.0", "v3.12.0+secret", 1)} {
		_, err := parseOfficeReport(invalid)
		require.ErrorIs(t, err, errOfficeProbe)
	}
}
