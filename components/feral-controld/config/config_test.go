package config_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/feral-file/ffos-user/components/feral-controld/config"
	constants "github.com/feral-file/ffos-user/components/feral-controld/constant"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

type testSetup struct {
	ctrl     *gomock.Controller
	ctx      context.Context
	mockOS   *mocks.MockOS
	mockJSON *mocks.MockJSON
	mockExec *mocks.MockExec
	cm       config.ConfigManager
	logger   *zap.Logger
}

func setup(t *testing.T) *testSetup {
	ctrl := gomock.NewController(t)
	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctx := context.Background()

	mockOS := mocks.NewMockOS(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	mockExec := mocks.NewMockExec(ctrl)
	cm := config.NewConfigManagerWithDeps(mockOS, mockJSON, mockExec)

	return &testSetup{
		ctrl:     ctrl,
		ctx:      ctx,
		mockOS:   mockOS,
		mockJSON: mockJSON,
		mockExec: mockExec,
		cm:       cm,
		logger:   logger,
	}
}

func (ts *testSetup) teardown() {
	config.ResetForTesting()
	ts.ctrl.Finish()
}

// setupMACExpectations sets up mock expectations for MAC info fetching.
// This mocks the actual nmcli and ethtool commands that getMACInfo calls.
func (ts *testSetup) setupMACExpectations() {
	// Mock nmcli command to get network devices
	nmcliCmd := mocks.NewMockExecCmd(ts.ctrl)
	nmcliCmd.EXPECT().Output().Return([]byte("enp1s0:ethernet\nwlp2s0:wifi"), nil).Times(1)
	ts.mockExec.EXPECT().CommandContext(gomock.Any(), "nmcli", "-t", "-f", "DEVICE,TYPE", "device").Return(nmcliCmd).Times(1)

	// Mock ethtool commands to get MAC addresses for each device
	ethtoolCmd1 := mocks.NewMockExecCmd(ts.ctrl)
	ethtoolCmd1.EXPECT().Output().Return([]byte("Permanent address: aa:bb:cc:dd:ee:ff"), nil).Times(1)
	ts.mockExec.EXPECT().CommandContext(gomock.Any(), "ethtool", "-P", "enp1s0").Return(ethtoolCmd1).Times(1)

	ethtoolCmd2 := mocks.NewMockExecCmd(ts.ctrl)
	ethtoolCmd2.EXPECT().Output().Return([]byte("Permanent address: 11:22:33:44:55:66"), nil).Times(1)
	ts.mockExec.EXPECT().CommandContext(gomock.Any(), "ethtool", "-P", "wlp2s0").Return(ethtoolCmd2).Times(1)
}

// Test ConfigManager interface

func TestConfigManager_Load_Success_ExistingFile(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	configData := `{
		"cdp": {
			"endpoint": "http://localhost:9222"
		},
		"relayer": {
			"endpoint": "wss://relay.feralfile.com",
			"apiKey": "test-api-key"
		},
		"logStreaming": {
			"sampleRate": 1,
			"environment": "test"
		}
	}`

	// Setup expectations
	ts.mockOS.EXPECT().
		ReadFile(constants.CONFIG_FILE).
		Return([]byte(configData), nil).
		Times(1)

	ts.mockOS.EXPECT().
		IsNotExist(nil).
		Return(false).
		Times(1)

	ts.mockJSON.EXPECT().
		Unmarshal([]byte(configData), gomock.Any()).
		DoAndReturn(func(data []byte, v interface{}) error {
			cfg := v.(*config.Config)
			cfg.RelayerConfig = &config.RelayerConfig{
				Endpoint: "wss://relay.feralfile.com",
				APIKey:   "test-api-key",
			}
			cfg.LogStreaming = json.RawMessage(`{"environment":"test"}`)
			return nil
		}).
		Times(1)

	// Setup MAC address expectations
	ts.setupMACExpectations()

	// Execute
	result, err := ts.cm.Load(ts.logger)

	// Verify
	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, "wss://relay.feralfile.com", result.RelayerConfig.Endpoint)
	assert.Equal(t, "test-api-key", result.RelayerConfig.APIKey)
	assert.Equal(t, "test", result.LogStreamingConfig(ts.logger).Environment)

	// Verify MAC info is populated as a map
	assert.NotNil(t, result.MACInfo)
	assert.Equal(t, "aa:bb:cc:dd:ee:ff", result.MACInfo["enp1s0"])
	assert.Equal(t, "11:22:33:44:55:66", result.MACInfo["wlp2s0"])
}

// A config without a "relayer" block loads as an empty one ("no legacy
// relayer"); main.go reads RelayerConfig.Endpoint unconditionally.
func TestConfigManager_Load_NoRelayerBlockYieldsEmptyConfig(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	configData := `{"relayV2":{"endpoint":"wss://relayer.feralfile.io"}}`
	ts.mockOS.EXPECT().ReadFile(constants.CONFIG_FILE).Return([]byte(configData), nil).Times(1)
	ts.mockOS.EXPECT().IsNotExist(nil).Return(false).Times(1)
	ts.mockJSON.EXPECT().
		Unmarshal([]byte(configData), gomock.Any()).
		DoAndReturn(func(data []byte, v interface{}) error { return json.Unmarshal(data, v) }).
		Times(1)
	ts.setupMACExpectations()

	result, err := ts.cm.Load(ts.logger)
	require.NoError(t, err)
	require.NotNil(t, result.RelayerConfig)
	assert.Empty(t, result.RelayerConfig.Endpoint)
	assert.Empty(t, result.RelayerConfig.APIKey)
}

func TestLogStreamingConfigIsPermissiveAndFailsClosed(t *testing.T) {
	t.Run("valid block", func(t *testing.T) {
		var c config.Config
		require.NoError(t, json.Unmarshal([]byte(`{"logStreaming":{"environment":"test","sampleRate":0.25,"playerSampleRate":0.75}}`), &c))
		stream := c.LogStreamingConfig(zap.NewNop())
		require.NotNil(t, stream)
		assert.Equal(t, "test", stream.Environment)
		require.NotNil(t, stream.SampleRate)
		require.NotNil(t, stream.PlayerSampleRate)
		assert.Equal(t, 0.25, *stream.SampleRate)
		assert.Equal(t, 0.75, *stream.PlayerSampleRate)
	})

	t.Run("wrong typed optional field does not fail top-level parse", func(t *testing.T) {
		var c config.Config
		require.NoError(t, json.Unmarshal([]byte(`{"logStreaming":{"sampleRate":"all"}}`), &c))
		stream := c.LogStreamingConfig(zaptest.NewLogger(t))
		require.NotNil(t, stream)
		require.NotNil(t, stream.SampleRate)
		assert.Zero(t, *stream.SampleRate)
	})

	t.Run("absent block preserves upload-all default", func(t *testing.T) {
		var c config.Config
		assert.Nil(t, c.LogStreamingConfig(zap.NewNop()))
	})
}

func TestConfigManager_Load_Success_AlreadyLoaded(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	configData := `{
		"cdp": {
			"endpoint": "http://localhost:9222"
		}
	}`

	// First load - should read from file
	ts.mockOS.EXPECT().
		ReadFile(constants.CONFIG_FILE).
		Return([]byte(configData), nil).
		Times(1)

	ts.mockOS.EXPECT().
		IsNotExist(nil).
		Return(false).
		Times(1)

	ts.mockJSON.EXPECT().
		Unmarshal([]byte(configData), gomock.Any()).
		DoAndReturn(func(data []byte, v interface{}) error {
			cfg := v.(*config.Config)
			cfg.RelayerConfig = &config.RelayerConfig{}
			return nil
		}).
		Times(1)

	// Setup MAC address expectations
	ts.setupMACExpectations()

	// First load
	result1, err1 := ts.cm.Load(ts.logger)
	assert.NoError(t, err1)

	// Second load - should return cached config without file operations
	result2, err2 := ts.cm.Load(ts.logger)
	assert.NoError(t, err2)
	assert.Equal(t, result1, result2)
}

func TestConfigManager_Load_Errors(t *testing.T) {
	tests := []struct {
		name      string
		setupFunc func(*testSetup)
		wantErr   string
	}{
		{
			name: "config file not found",
			setupFunc: func(ts *testSetup) {
				notFoundErr := &os.PathError{Op: "open", Path: constants.CONFIG_FILE, Err: os.ErrNotExist}

				ts.mockOS.EXPECT().
					ReadFile(constants.CONFIG_FILE).
					Return(nil, notFoundErr).
					Times(1)

				ts.mockOS.EXPECT().
					IsNotExist(notFoundErr).
					Return(true).
					Times(1)
			},
			wantErr: "config file not found",
		},
		{
			name: "read file error",
			setupFunc: func(ts *testSetup) {
				readErr := fmt.Errorf("permission denied")

				ts.mockOS.EXPECT().
					ReadFile(gomock.Any()).
					Return(nil, readErr).
					Times(1)

				ts.mockOS.EXPECT().
					IsNotExist(readErr).
					Return(false).
					Times(1)
			},
			wantErr: "failed to read config file",
		},
		{
			name: "JSON unmarshal error",
			setupFunc: func(ts *testSetup) {
				invalidJSON := `{"invalid": json}`

				ts.mockOS.EXPECT().
					ReadFile(gomock.Any()).
					Return([]byte(invalidJSON), nil).
					Times(1)

				ts.mockOS.EXPECT().
					IsNotExist(nil).
					Return(false).
					Times(1)

				ts.mockJSON.EXPECT().
					Unmarshal([]byte(invalidJSON), gomock.Any()).
					Return(fmt.Errorf("invalid character 'j' looking for beginning of value")).
					Times(1)
			},
			wantErr: "failed to parse config file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()

			tt.setupFunc(ts)

			result, err := ts.cm.Load(ts.logger)

			assert.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Nil(t, result)
		})
	}
}

func TestConfigManager_Get_InitialCall(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	cm := config.NewConfigManager()
	result := cm.Get()

	assert.NotNil(t, result)
	assert.NotNil(t, result.RelayerConfig)
	assert.Nil(t, result.LogStreaming)
	assert.Empty(t, result.RelayerConfig.Endpoint)
	assert.Empty(t, result.RelayerConfig.APIKey)
}

func TestConfigManager_Get_AfterLoad(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	configData := `{
		"cdp": {
			"endpoint": "http://localhost:9222"
		},
		"relayer": {
			"endpoint": "wss://relay.feralfile.com"
		}
	}`

	// Setup successful load
	ts.mockOS.EXPECT().
		ReadFile(gomock.Any()).
		Return([]byte(configData), nil).
		Times(1)

	ts.mockOS.EXPECT().
		IsNotExist(nil).
		Return(false).
		Times(1)

	ts.mockJSON.EXPECT().
		Unmarshal([]byte(configData), gomock.Any()).
		DoAndReturn(func(data []byte, v interface{}) error {
			cfg := v.(*config.Config)
			cfg.RelayerConfig = &config.RelayerConfig{
				Endpoint: "wss://relay.feralfile.com",
			}
			return nil
		}).
		Times(1)

	// Setup MAC address expectations
	ts.setupMACExpectations()

	// Load config
	loadedConfig, err := ts.cm.Load(ts.logger)
	assert.NoError(t, err)

	// Get should return the same config
	result := ts.cm.Get()
	assert.Equal(t, loadedConfig, result)
	assert.Equal(t, "wss://relay.feralfile.com", result.RelayerConfig.Endpoint)
}

// Test concurrent access patterns with ConfigManager

func TestConfigManager_ConcurrentGet(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	// Test concurrent Get calls
	const numGoroutines = 20
	results := make(chan *config.Config, numGoroutines)

	for range numGoroutines {
		go func() {
			result := ts.cm.Get()
			results <- result
		}()
	}

	// Collect results
	var configs []*config.Config
	for range numGoroutines {
		result := <-results
		assert.NotNil(t, result)
		assert.NotNil(t, result.RelayerConfig)
		assert.Nil(t, result.LogStreaming)
		assert.Empty(t, result.RelayerConfig.Endpoint)
		configs = append(configs, result)
	}

	// Verify all results are identical (due to mutex protection)
	firstConfig := configs[0]
	for i, cfg := range configs {
		assert.Equal(t, firstConfig.RelayerConfig.Endpoint, cfg.RelayerConfig.Endpoint,
			"concurrent Get %d: relayer endpoint mismatch", i)
	}
}

func TestConfigManager_ConcurrentLoad(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	configData := `{
		"cdp": {
			"endpoint": "http://concurrent-test:9222"
		},
		"relayer": {
			"endpoint": "wss://concurrent-relay.test.com"
		}
	}`

	const numGoroutines = 5

	// Expect ReadFile to succeed only once (first caller wins, others get cached result)
	ts.mockOS.EXPECT().
		ReadFile(constants.CONFIG_FILE).
		Return([]byte(configData), nil).
		Times(1)

	ts.mockOS.EXPECT().
		IsNotExist(nil).
		Return(false).
		Times(1)

	ts.mockJSON.EXPECT().
		Unmarshal([]byte(configData), gomock.Any()).
		DoAndReturn(func(data []byte, v interface{}) error {
			cfg := v.(*config.Config)
			cfg.RelayerConfig = &config.RelayerConfig{
				Endpoint: "wss://concurrent-relay.test.com",
			}
			return nil
		}).
		Times(1)

	// Setup MAC address expectations
	ts.setupMACExpectations()

	// Execute concurrent loads
	results := make(chan *config.Config, numGoroutines)
	errors := make(chan error, numGoroutines)

	for range numGoroutines {
		go func() {
			result, err := ts.cm.Load(ts.logger)
			results <- result
			errors <- err
		}()
	}

	// Collect results
	var loadedConfigs []*config.Config
	for range numGoroutines {
		result := <-results
		err := <-errors
		assert.NoError(t, err, "expected no error from concurrent load")
		assert.NotNil(t, result, "expected non-nil config from concurrent load")
		loadedConfigs = append(loadedConfigs, result)
	}

	// Verify all results are identical (due to mutex protection and caching)
	firstConfig := loadedConfigs[0]
	for i, loadedConfig := range loadedConfigs {
		assert.Equal(t, firstConfig.RelayerConfig.Endpoint, loadedConfig.RelayerConfig.Endpoint,
			"concurrent load %d: relayer endpoint mismatch", i)
	}

	// Verify the expected values
	assert.Equal(t, "wss://concurrent-relay.test.com", firstConfig.RelayerConfig.Endpoint)
}

// Test config package-level functions
func TestConfig_Load_Success(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	// Use ConfigManager with mocked dependencies for testing global Load function
	cm := config.NewConfigManagerWithDeps(ts.mockOS, ts.mockJSON, ts.mockExec)
	config.InjectConfigManagerForTesting(cm)

	configData := `{
		"cdp": {
			"endpoint": "http://global-test:9222"
		}
	}`

	ts.mockOS.EXPECT().
		ReadFile(constants.CONFIG_FILE).
		Return([]byte(configData), nil).
		Times(1)

	ts.mockOS.EXPECT().
		IsNotExist(nil).
		Return(false).
		Times(1)

	ts.mockJSON.EXPECT().
		Unmarshal([]byte(configData), gomock.Any()).
		DoAndReturn(func(data []byte, v interface{}) error {
			cfg := v.(*config.Config)
			cfg.RelayerConfig = &config.RelayerConfig{}
			return nil
		}).
		Times(1)

	// Setup MAC address expectations
	ts.setupMACExpectations()

	result, err := config.Load(ts.logger)

	assert.NoError(t, err)
	assert.NotNil(t, result)

	// Verify MAC info is populated as a map
	assert.NotNil(t, result.MACInfo)
	assert.Equal(t, "aa:bb:cc:dd:ee:ff", result.MACInfo["enp1s0"])
	assert.Equal(t, "11:22:33:44:55:66", result.MACInfo["wlp2s0"])
}

func TestConfig_Get_Success(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	result := config.Get()

	assert.NotNil(t, result)
	assert.NotNil(t, result.RelayerConfig)
	assert.Nil(t, result.LogStreaming)
	assert.Empty(t, result.RelayerConfig.Endpoint)
}

// TestProvisioningTuningPermissiveDecode pins the §3 config hazard rule: a
// syntactically valid but wrong-typed provisioning block logs and falls back
// to defaults WITHOUT failing the load (config.Load failing is fatal under
// Restart=always), while a well-formed block decodes and an absent one yields
// zeros (the machine's defaults).
func TestProvisioningTuningPermissiveDecode(t *testing.T) {
	t.Run("absent block yields zeros", func(t *testing.T) {
		c := &config.Config{}
		got := c.ProvisioningTuning(zap.NewNop())
		assert.Equal(t, config.ProvisioningTuning{}, got)
	})

	t.Run("well-formed block decodes", func(t *testing.T) {
		c := &config.Config{Provisioning: []byte(`{"setupIncompleteDisabled":true,"episodeApPhaseSeconds":120}`)}
		got := c.ProvisioningTuning(zap.NewNop())
		assert.True(t, got.SetupIncompleteDisabled)
		assert.Equal(t, 120, got.EpisodeApPhaseSeconds)
	})

	t.Run("wrong-typed block falls back to defaults without failing", func(t *testing.T) {
		c := &config.Config{Provisioning: []byte(`"not an object"`)}
		got := c.ProvisioningTuning(zap.NewNop())
		assert.Equal(t, config.ProvisioningTuning{}, got)
	})

	t.Run("wrong-typed block survives the whole-config parse", func(t *testing.T) {
		// The RawMessage field must swallow a wrong-typed (but syntactically
		// valid) block at Load time — the strictness stays scoped to existing
		// keys.
		var c config.Config
		err := json.Unmarshal([]byte(`{"provisioning": 42, "enableHub": true}`), &c)
		require.NoError(t, err, "a wrong-typed provisioning block must not fail the parse")
		assert.Equal(t, config.ProvisioningTuning{}, c.ProvisioningTuning(zap.NewNop()))
	})
}

func TestGatewayUserAgentTuningDecodesHostsAndUserAgent(t *testing.T) {
	t.Parallel()

	var c config.Config
	raw := `{"gatewayUserAgent":{"userAgent":"feral-player/9.9","hosts":["ipfs.io","https://dweb.link"],"replacementGateway":"https://gw.example/ipfs/"}}`
	require.NoError(t, json.Unmarshal([]byte(raw), &c))

	g := c.GatewayUserAgentTuning(zaptest.NewLogger(t))
	require.NotNil(t, g)
	assert.Equal(t, "feral-player/9.9", g.UserAgent)
	assert.Equal(t, []string{"ipfs.io", "https://dweb.link"}, g.Hosts)
	assert.Equal(t, "https://gw.example/ipfs/", g.ReplacementGateway)
	assert.True(t, g.IsEnabled(), "a block without \"enabled\" stays ON")
}

// The whole reason gatewayUserAgent is held as RawMessage: a wrong-typed
// value inside an OPTIONAL block must not fail config.Load. Load failure is
// Fatal, and under Restart=always (the unit sets StartLimitIntervalSec=0 so
// it never latches dead) that is an unbounded crash loop which takes the LAN
// hub, captive portal, provisioning and claiming down with it — every remote
// recovery surface, over a typo in a block whose purpose is to be hand-edited.
func TestGatewayUserAgentMalformedBlockIsNotFatal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{name: "hosts is a string, not an array", raw: `{"gatewayUserAgent":{"hosts":"ipfs.io"}}`},
		{name: "enabled is a string, not a bool", raw: `{"gatewayUserAgent":{"enabled":"yes"}}`},
		{name: "userAgent is a number", raw: `{"gatewayUserAgent":{"userAgent":123}}`},
		{name: "whole block is a string", raw: `{"gatewayUserAgent":"off"}`},
		{name: "whole block is an array", raw: `{"gatewayUserAgent":["ipfs.io"]}`},
		{name: "hosts holds non-strings", raw: `{"gatewayUserAgent":{"hosts":[1,2,3]}}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var c config.Config
			// The top-level unmarshal is the step that used to die. It must
			// now survive every shape above.
			require.NoError(t, json.Unmarshal([]byte(tt.raw), &c),
				"a malformed optional block must not fail the whole config parse")

			// And the permissive decode must report "absent" rather than
			// returning a half-populated section, so callers fall back to
			// the built-in defaults.
			assert.Nil(t, c.GatewayUserAgentTuning(zaptest.NewLogger(t)))
		})
	}
}

// The permissive fallback must not swallow the OFF switch. Defaults are ON,
// so a block that fails to decode as a whole while carrying an explicit
// "enabled": false is the one case where falling back to defaults would
// override the operator instead of merely ignoring them — re-arming the
// rewrite on a device that asked for none, with only a log line to show it.
func TestGatewayUserAgentMalformedBlockStillHonorsExplicitDisable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		raw         string
		wantEnabled bool
	}{
		{
			name:        "sibling field is wrong-typed but enabled:false is readable",
			raw:         `{"gatewayUserAgent":{"enabled":false,"hosts":"ipfs.io"}}`,
			wantEnabled: false,
		},
		{
			name:        "sibling field is wrong-typed and enabled:true is readable",
			raw:         `{"gatewayUserAgent":{"enabled":true,"hosts":"ipfs.io"}}`,
			wantEnabled: true,
		},
		{
			// The switch ITSELF is unreadable, so there is no stated
			// intent to honor — this is the case the fallback reasons
			// about, and it must still land on the defaults.
			name:        "enabled itself is wrong-typed",
			raw:         `{"gatewayUserAgent":{"enabled":"no","hosts":"ipfs.io"}}`,
			wantEnabled: true,
		},
		{
			// A block that is not even an object carries no recoverable
			// switch.
			name:        "whole block is a string",
			raw:         `{"gatewayUserAgent":"off"}`,
			wantEnabled: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var c config.Config
			require.NoError(t, json.Unmarshal([]byte(tt.raw), &c))

			g := c.GatewayUserAgentTuning(zaptest.NewLogger(t))
			assert.Equal(t, tt.wantEnabled, g.IsEnabled())

			if !tt.wantEnabled {
				// Only the switch is recovered. Honoring a scope read out
				// of a block that did not parse would be inventing intent.
				require.NotNil(t, g)
				assert.Nil(t, g.Hosts, "a malformed block yields no host scope")
				assert.Empty(t, g.UserAgent, "a malformed block yields no user agent")
			}
		})
	}
}

// TestSourceProbeConfig pins the preflight kill switch's config shape: an
// absent block means enabled (nil section), and the explicit opt-out decodes.
// The flag is the fleet's only preflight remedy short of a package rollback,
// so its parse behavior must not drift silently.
func TestSourceProbeConfig(t *testing.T) {
	t.Parallel()

	var c config.Config
	require.NoError(t, json.Unmarshal([]byte(`{}`), &c))
	assert.Nil(t, c.SourceProbe, "absent block leaves the preflight ON")

	var d config.Config
	require.NoError(t, json.Unmarshal([]byte(`{"sourceProbe":{"disabled":true}}`), &d))
	require.NotNil(t, d.SourceProbe)
	assert.True(t, d.SourceProbe.Disabled)
}

// An absent block and a well-formed block must both keep working — the
// permissive path must not have made the normal path lossy.
func TestGatewayUserAgentTuningAbsentBlock(t *testing.T) {
	t.Parallel()

	var c config.Config
	require.NoError(t, json.Unmarshal([]byte(`{}`), &c))

	g := c.GatewayUserAgentTuning(zaptest.NewLogger(t))
	assert.Nil(t, g)
	assert.True(t, g.IsEnabled(), "an absent block leaves the rewrite ON")
}

// A nil logger must not panic: config decoding runs before the final logger
// exists on some paths.
func TestGatewayUserAgentTuningNilLogger(t *testing.T) {
	t.Parallel()

	var c config.Config
	require.NoError(t, json.Unmarshal([]byte(`{"gatewayUserAgent":{"hosts":"bad"}}`), &c))
	assert.NotPanics(t, func() { c.GatewayUserAgentTuning(nil) })
}

// TestContentPolicyTuningPermissiveDecode pins the same §3 config hazard rule
// for the operator-only unrated-archive gate: a hand-edited typo that is still
// valid JSON must leave the gate inactive and log, never fail config.Load —
// which is FATAL under Restart=always and would take the LAN hub, captive
// portal, provisioning and claiming down with it.
func TestContentPolicyTuningPermissiveDecode(t *testing.T) {
	t.Run("absent block leaves the gate inactive", func(t *testing.T) {
		c := &config.Config{}
		assert.Equal(t, config.ContentPolicyConfig{}, c.ContentPolicyTuning(zap.NewNop()))
	})

	t.Run("well-formed block decodes", func(t *testing.T) {
		c := &config.Config{ContentPolicy: []byte(`{"blockUnratedCurated":true}`)}
		assert.True(t, c.ContentPolicyTuning(zap.NewNop()).BlockUnratedCurated)
	})

	t.Run("wrong-typed value leaves the gate inactive without failing", func(t *testing.T) {
		c := &config.Config{ContentPolicy: []byte(`{"blockUnratedCurated":"true"}`)}
		assert.Equal(t, config.ContentPolicyConfig{}, c.ContentPolicyTuning(zap.NewNop()))
	})

	t.Run("wrong-typed block survives the whole-config parse", func(t *testing.T) {
		var c config.Config
		err := json.Unmarshal([]byte(`{"contentPolicy": {"blockUnratedCurated": "true"}, "enableHub": true}`), &c)
		require.NoError(t, err, "a wrong-typed contentPolicy block must not fail the parse")
		assert.Equal(t, config.ContentPolicyConfig{}, c.ContentPolicyTuning(zap.NewNop()))
	})
}

func TestControlTuning(t *testing.T) {
	assert.Equal(t, config.ControlConfig{}, (&config.Config{}).ControlTuning(zap.NewNop()))
	c := &config.Config{Control: []byte(`{"enabled":true}`)}
	assert.Equal(t, config.ControlConfig{Enabled: true}, c.ControlTuning(zap.NewNop()))
	// A stale "enforced" key (removed, feral-file#3551) is ignored, whatever
	// its value.
	c = &config.Config{Control: []byte(`{"enabled":true,"enforced":true}`)}
	assert.Equal(t, config.ControlConfig{Enabled: true}, c.ControlTuning(zap.NewNop()))
	c = &config.Config{Control: []byte(`{"enabled":true,"enforced":"yes"}`)}
	assert.Equal(t, config.ControlConfig{Enabled: true}, c.ControlTuning(zap.NewNop()))
	c = &config.Config{Control: []byte(`{"enabled":"yes"}`)}
	assert.Equal(t, config.ControlConfig{Malformed: true}, c.ControlTuning(zap.NewNop()))
	c = &config.Config{Control: []byte(`[true]`)}
	assert.Equal(t, config.ControlConfig{Malformed: true}, c.ControlTuning(zap.NewNop()))
}

// TestLeftoverRasterBlockIsIgnored: controld once read a device Raster key
// from a `raster` block. The device no longer calls Raster at all (the key
// lives only in ff-source-resolver-service, feral-file/feral-file#3612), so
// the block is gone from the schema, but a device whose controld.json still
// carries one must keep booting: config.Load failing is fatal under
// Restart=always.
func TestLeftoverRasterBlockIsIgnored(t *testing.T) {
	var c config.Config
	err := json.Unmarshal([]byte(`{"raster": {"apiKey": "rk_live_abc"}, "enableHub": true}`), &c)
	require.NoError(t, err, "a leftover raster block must not fail the parse")
	assert.True(t, c.HubEnabled())
}

func TestMediaHealthTuning(t *testing.T) {
	t.Run("absent block is enabled with defaults", func(t *testing.T) {
		c := &config.Config{}
		got := c.MediaHealthTuning(nil)
		if got.Disabled || got.Malformed || got.ProbeMaxBytes != 0 || got.Lookahead != 0 || len(got.KnownBadPageMarkers) != 0 {
			t.Fatalf("unexpected defaults: %+v", got)
		}
	})
	t.Run("decodes every field", func(t *testing.T) {
		c := &config.Config{MediaHealth: []byte(`{"disabled":true,"knownBadPageMarkers":["gateway time-out"],"probeMaxBytes":4096,"lookahead":-1}`)}
		got := c.MediaHealthTuning(nil)
		if !got.Disabled || got.ProbeMaxBytes != 4096 || got.Lookahead != -1 || len(got.KnownBadPageMarkers) != 1 {
			t.Fatalf("unexpected decode: %+v", got)
		}
	})
	t.Run("malformed block reads as defaults, never fatal", func(t *testing.T) {
		c := &config.Config{MediaHealth: []byte(`{"disabled":"yes"}`)}
		got := c.MediaHealthTuning(nil)
		if got.Disabled || !got.Malformed {
			t.Fatalf("expected defaults with Malformed set: %+v", got)
		}
	})
	t.Run("malformed sibling keeps an explicit disable", func(t *testing.T) {
		c := &config.Config{MediaHealth: []byte(`{"disabled":true,"castItems":"8"}`)}
		got := c.MediaHealthTuning(nil)
		if !got.Disabled || !got.Malformed {
			t.Fatalf("the kill switch must survive a malformed sibling: %+v", got)
		}
	})
	t.Run("retired sourceProbe.disabled still disables", func(t *testing.T) {
		c := &config.Config{SourceProbe: &config.SourceProbeConfig{Disabled: true}}
		if !c.MediaHealthTuning(nil).Disabled {
			t.Fatal("sourceProbe.disabled must keep its meaning")
		}
	})
	t.Run("l1 is absent by default and decodes every field", func(t *testing.T) {
		if got := (&config.Config{}).MediaHealthTuning(nil); got.L1 != nil {
			t.Fatalf("l1 must be absent (off) by default: %+v", got.L1)
		}
		c := &config.Config{MediaHealth: []byte(`{"l1":{"enabled":true,"maxPerNight":50,"minAsleepSeconds":300,"blankVarianceThreshold":0.002,"settleMs":5000,"confirmSettleMs":9000,"knownBad":[{"phash":"0xabc","maxDistance":6,"label":"kubo-500"}]}}`)}
		got := c.MediaHealthTuning(nil)
		if got.L1 == nil || !got.L1.Enabled || got.L1.MaxPerNight != 50 || got.L1.MinAsleepSeconds != 300 || got.L1.BlankVarianceThreshold != 0.002 ||
			got.L1.SettleMs != 5000 || got.L1.ConfirmSettleMs != 9000 || len(got.L1.KnownBad) != 1 ||
			got.L1.KnownBad[0].PHash != "0xabc" || got.L1.KnownBad[0].MaxDistance != 6 || got.L1.KnownBad[0].Label != "kubo-500" {
			t.Fatalf("unexpected l1 decode: %+v", got.L1)
		}
		c = &config.Config{MediaHealth: []byte(`{"l1":{}}`)}
		if got := c.MediaHealthTuning(nil); got.L1 == nil || got.L1.Enabled {
			t.Fatalf("an empty l1 block is present but off: %+v", got.L1)
		}
	})
}

func TestOnchfsTuning(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want config.OnchfsConfig
	}{
		{"absent block is the defaults", `{}`, config.OnchfsConfig{}},
		{"chains and timeout", `{"onchfs":{"chains":{"eip155:1":{"rpc":["https://a.example"]}},"requestTimeoutSeconds":20}}`,
			config.OnchfsConfig{Chains: map[string]config.OnchfsChainConfig{"eip155:1": {RPC: []string{"https://a.example"}}}, RequestTimeoutSeconds: 20}},
		{"explicit disable", `{"onchfs":{"disabled":true}}`, config.OnchfsConfig{Disabled: true}},
		{"malformed sibling keeps an explicit disable", `{"onchfs":{"disabled":true,"chains":"eth"}}`, config.OnchfsConfig{Disabled: true}},
		{"malformed block is the defaults", `{"onchfs":{"chains":{"eip155:1":{"rpc":"https://a.example"}}}}`, config.OnchfsConfig{}},
		{"wrong-typed disable is the defaults", `{"onchfs":{"disabled":"yes"}}`, config.OnchfsConfig{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var c config.Config
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &c), "a bad onchfs block must never fail the whole config")
			assert.Equal(t, tc.want, c.OnchfsTuning(zaptest.NewLogger(t)))
			assert.NotPanics(t, func() { c.OnchfsTuning(nil) })
		})
	}
}

// Web3Tuning follows OnchfsTuning's rule: a typo in a hand-edited optional
// block must never fail config.Load, which is fatal under Restart=always,
// and an explicit "disabled": true survives a sibling field that does not
// decode (feral-file#3599).
func TestWeb3TuningPermissiveDecode(t *testing.T) {
	cases := map[string]struct {
		raw          string
		wantDisabled bool
		wantChains   int
		wantTimeout  int
	}{
		"absent block is the built-in defaults":   {"", false, 0, 0},
		"a full block decodes":                    {`{"chains":{"1":{"rpc":["https://a.example"]}},"requestTimeoutSeconds":20}`, false, 1, 20},
		"the kill switch decodes":                 {`{"disabled":true}`, true, 0, 0},
		"a malformed block is the defaults":       {`{"chains":`, false, 0, 0},
		"a malformed block keeps an explicit off": {`{"disabled":true,"chains":[]}`, true, 0, 0},
		"a CAIP-2 key is accepted as a map key":   {`{"chains":{"eip155:8453":{"rpc":["https://b.example"]}}}`, false, 1, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &config.Config{}
			if tc.raw != "" {
				c.Web3 = json.RawMessage(tc.raw)
			}
			got := c.Web3Tuning(zaptest.NewLogger(t))
			if got.Disabled != tc.wantDisabled {
				t.Errorf("Disabled = %v, want %v", got.Disabled, tc.wantDisabled)
			}
			if len(got.Chains) != tc.wantChains {
				t.Errorf("Chains = %v, want %d entries", got.Chains, tc.wantChains)
			}
			if got.RequestTimeoutSeconds != tc.wantTimeout {
				t.Errorf("RequestTimeoutSeconds = %d, want %d", got.RequestTimeoutSeconds, tc.wantTimeout)
			}
		})
	}
	// A nil logger must not panic: the tuning is read before the logger is
	// always available in some call paths.
	c := &config.Config{Web3: json.RawMessage(`{"chains":`)}
	if got := c.Web3Tuning(nil); got.Disabled {
		t.Error("a malformed block with a nil logger must still default to enabled")
	}
}

// ArweaveTuning follows Web3Tuning's salvage-not-reject rule: a malformed
// optional block never fails config.Load, and an explicit "disabled": true
// survives a sibling field that does not decode.
func TestArweaveTuningPermissiveDecode(t *testing.T) {
	cases := map[string]struct {
		raw          string
		wantDisabled bool
		wantNodes    int
		wantTimeout  int
	}{
		"absent block is the built-in defaults":   {"", false, 0, 0},
		"a full block decodes":                    {`{"nodes":["https://a.example","https://b.example"],"requestTimeoutSeconds":20}`, false, 2, 20},
		"the kill switch decodes":                 {`{"disabled":true}`, true, 0, 0},
		"a malformed block is the defaults":       {`{"nodes":`, false, 0, 0},
		"a malformed block keeps an explicit off": {`{"disabled":true,"nodes":{}}`, true, 0, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &config.Config{}
			if tc.raw != "" {
				c.Arweave = json.RawMessage(tc.raw)
			}
			got := c.ArweaveTuning(zaptest.NewLogger(t))
			if got.Disabled != tc.wantDisabled || len(got.Nodes) != tc.wantNodes || got.RequestTimeoutSeconds != tc.wantTimeout {
				t.Errorf("got %+v, want disabled=%v nodes=%d timeout=%d", got, tc.wantDisabled, tc.wantNodes, tc.wantTimeout)
			}
		})
	}
	c := &config.Config{Arweave: json.RawMessage(`{"nodes":`)}
	if got := c.ArweaveTuning(nil); got.Disabled {
		t.Error("a malformed block with a nil logger must still default to enabled")
	}
}

func TestIPFSTuningPermissiveDecode(t *testing.T) {
	c := &config.Config{IPFS: json.RawMessage(`{"gateways":["https://a.example"],"stallTimeoutSeconds":5}`)}
	got := c.IPFSTuning(zaptest.NewLogger(t))
	if got.Disabled || len(got.Gateways) != 1 || got.StallTimeoutSeconds != 5 {
		t.Errorf("got %+v", got)
	}
	c.IPFS = json.RawMessage(`{"disabled":true,"gateways":{}}`)
	if !c.IPFSTuning(zaptest.NewLogger(t)).Disabled {
		t.Error("an explicit off survives a malformed sibling")
	}
}
