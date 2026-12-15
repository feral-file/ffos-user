package playercontrol

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAuthoredDisplay(t *testing.T) {
	for _, tc := range []struct {
		name, defaults, item, want string
	}{
		{
			"device settings stay local",
			`{}`, `{}`, `{"userOverrides":true}`,
		},
		{
			"later layers replace individual fields",
			`{"display":{"scaling":"fit","background":"#ffffff","margin":12,"loop":true,"imageRendering":"pixelated"}}`,
			`{
				"inlineManifest":{"controls":{"display":{"scaling":"fill","background":"#aaaaaa","margin":10,"loop":false}}},
				"resolvedManifest":{"controls":{"display":{"scaling":"auto","background":"#bbbbbb","margin":5}}},
				"override":{"display":{"scaling":"fill","background":"#123456"}},
				"display":{"scaling":"stretch"}
			}`,
			`{"scaling":"stretch","background":"#123456","margin":5,"loop":false,"imageRendering":"pixelated","userOverrides":true}`,
		},
		{
			"merge field exceptions without changing the blanket default",
			`{"display":{"userOverrides":false}}`,
			`{
				"inlineManifest":{"controls":{"display":{"userOverrides":{"duration":true,"background":true}}}},
				"resolvedManifest":{"controls":{"display":{"userOverrides":{"scaling":true}}}},
				"override":{"display":{"userOverrides":{"background":false}}},
				"display":{"userOverrides":{"margin":true},"overridePermissions":{"background":true}}
			}`,
			`{"userOverrides":false,"overridePermissions":{"duration":true,"background":false,"scaling":true,"margin":true}}`,
		},
		{
			"blanket permission resets earlier exceptions",
			`{"display":{"userOverrides":{"duration":false,"scaling":false}}}`,
			`{"override":{"display":{"userOverrides":true}},"display":{"userOverrides":{"margin":false}}}`,
			`{"userOverrides":true,"overridePermissions":{"margin":false}}`,
		},
		{
			"publisher cannot inject derived permissions",
			`{"display":{"userOverrides":{"scaling":true}}}`,
			`{"display":{"userOverrides":false,"overridePermissions":{"scaling":true}}}`,
			`{"userOverrides":false}`,
		},
		{
			"canonical spelling wins within one layer",
			`{}`, `{"display":{"autoplay":false,"autoPlay":true}}`, `{"autoplay":false,"userOverrides":true}`,
		},
		{
			"legacy spelling overrides prior layer",
			`{"display":{"autoplay":true}}`, `{"display":{"autoPlay":false}}`, `{"autoplay":false,"userOverrides":true}`,
		},
		{
			"restored nonboolean autoplay is ignored",
			`{"display":{"autoPlay":false}}`, `{"display":{"autoplay":"yes","autoPlay":1}}`, `{"autoplay":false,"userOverrides":true}`,
		},
		{
			"only authored display paths participate",
			`{"controls":{"display":{"scaling":"fit"}}}`,
			`{"inlineManifest":{"display":{"margin":1}},"override":{"controls":{"display":{"loop":false}}},"display":{"extra":"keep"}}`,
			`{"extra":"keep","userOverrides":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var defaults, item map[string]any
			require.NoError(t, json.Unmarshal([]byte(tc.defaults), &defaults))
			require.NoError(t, json.Unmarshal([]byte(tc.item), &item))
			got, err := json.Marshal(authoredDisplay(defaults, item))
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(got))
			after, err := json.Marshal([]any{defaults, item})
			require.NoError(t, err)
			require.JSONEq(t, "["+tc.defaults+","+tc.item+"]", string(after), "preserve the admitted document")
		})
	}
}
