package llm

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go/logging"

	"github.com/Victoroide/axiom-engine/internal/service"
)

// identityLimit ends a request for credentials or for the region of the instance.
const identityLimit = 30 * time.Second

// errNoCredentials replaces every error about credentials, because those of the SDK
// can contain paths, profiles, accounts and roles.
var errNoCredentials = errors.New("no usable AWS credentials")

var errNoAuthorities = errors.New("no certificate in the file of AWS_CA_BUNDLE")

func withoutCredentials() error {
	return &service.UpstreamError{Class: service.ErrUpstreamUnavailable, Reason: service.ReasonCredentials, Err: errNoCredentials}
}

// bedrockSettings is what the environment and the AWS files said at one time.
type bedrockSettings struct {
	client   *bedrockruntime.Client
	attempts int
	mode     aws.RetryMode
	retryer  aws.Retryer
}

// loadBedrock reads the settings. A region that startup has validated wins over all others.
func loadBedrock(ctx context.Context, region string, connect time.Duration) (*bedrockSettings, error) {
	client, err := identityClient()
	if err != nil {
		return nil, err
	}
	metadata := &metadataClient{}
	cfg, err := loadAWS(ctx, region, client, metadata)
	if err != nil {
		return nil, withoutCredentials()
	}
	metadata.Client = imds.NewFromConfig(cfg, func(o *imds.Options) { o.EnableFallback = aws.FalseTernary })
	if cfg.Region == "" {
		instance, err := metadata.GetRegion(ctx, nil)
		if err != nil {
			// Without credentials either, those are the first thing to set.
			if cfg.Credentials != nil && !hasAPIKey() {
				if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
					return nil, withoutCredentials()
				}
			}
			return nil, unavailable(err)
		}
		// The requests to STS need the region too, so everything is read with it again.
		if cfg, err = loadAWS(ctx, instance.Region, client, metadata); err != nil {
			return nil, withoutCredentials()
		}
	}
	if cfg.Credentials != nil {
		cfg.Credentials = quietCredentials{cfg.Credentials}
	}
	base, ok := cfg.HTTPClient.(*awshttp.BuildableClient)
	if !ok {
		return nil, unavailable(errNotConnected)
	}
	// Without a key for it, another scheme than the signature makes the SDK panic.
	cfg.AuthSchemePreference = nil
	cfg.HTTPClient = newBedrockTransport(base.GetTransport(), connect)
	return &bedrockSettings{
		client: bedrockruntime.NewFromConfig(cfg), attempts: cfg.RetryMaxAttempts, mode: cfg.RetryMode,
		retryer: newRetryer(cfg.RetryMaxAttempts, cfg.RetryMode),
	}, nil
}

func hasAPIKey() bool { return os.Getenv("AWS_BEARER_TOKEN_BEDROCK") != "" }

// loadAWS finds the credentials in this order: variables, profile, web identity,
// container, instance. The SDK alone would take a web identity before the profile.
func loadAWS(ctx context.Context, region string, client *awshttp.BuildableClient, metadata *metadataClient) (aws.Config, error) {
	key, secret, bearer := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), hasAPIKey()
	if !bearer && (key == "") != (secret == "") {
		return aws.Config{}, errNoCredentials
	}
	options := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithHTTPClient(client),
		// The SDK would write lines of its own to standard error.
		awsconfig.WithLogger(logging.Nop{}),
		// The automatic mode asks the instance metadata even if nothing else needs it.
		awsconfig.WithDefaultsMode(aws.DefaultsModeLegacy),
		awsconfig.WithEC2RoleCredentialOptions(func(o *ec2rolecreds.Options) { o.Client = metadata }),
	}
	if region != "" {
		options = append(options, awsconfig.WithRegion(region))
	}
	var keys aws.CredentialsProvider
	if key != "" && secret != "" {
		keys = credentials.NewStaticCredentialsProvider(key, secret, os.Getenv("AWS_SESSION_TOKEN"))
		options = append(options, awsconfig.WithCredentialsProvider(keys))
	}
	named := os.Getenv("AWS_PROFILE")
	profile := cmp.Or(named, "default")
	cfg, err := awsconfig.LoadDefaultConfig(ctx, append(options, awsconfig.WithSharedConfigProfile(profile))...)
	var absent awsconfig.SharedConfigProfileNotExistError
	missing := errors.As(err, &absent) && absent.Profile == profile
	switch {
	case missing && named != "" && (keys != nil || bearer):
		// The variables are complete without the profile.
		env, err := awsconfig.NewEnvConfig()
		cfg := aws.Config{
			Region: cmp.Or(region, env.Region), Credentials: keys, HTTPClient: client, Logger: logging.Nop{},
			RetryMaxAttempts: env.RetryMaxAttempts, RetryMode: env.RetryMode, ConfigSources: []any{env},
		}
		if env.BaseEndpoint != "" && !aws.ToBool(env.IgnoreConfiguredEndpoints) {
			cfg.BaseEndpoint = &env.BaseEndpoint
		}
		return cfg, err
	case missing && named == "", err == nil && keys == nil && os.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE") != "" && !hasCredentials(selectedProfile(cfg)):
		return awsconfig.LoadDefaultConfig(ctx, options...)
	case err == nil && keys == nil:
		if quiet := quietProcess(cfg, selectedProfile(cfg)); quiet != nil {
			cfg.Credentials = aws.NewCredentialsCache(quiet)
		}
	}
	return cfg, err
}

// selectedProfile returns the profile that the settings use, or an empty one.
func selectedProfile(cfg aws.Config) *awsconfig.SharedConfig {
	for _, source := range cfg.ConfigSources {
		if profile, ok := source.(awsconfig.SharedConfig); ok {
			return &profile
		}
	}
	return &awsconfig.SharedConfig{}
}

// hasCredentials reports whether a profile says where credentials come from.
func hasCredentials(p *awsconfig.SharedConfig) bool {
	return p.Credentials.HasKeys() || cmp.Or(p.SourceProfileName, p.CredentialSource, p.CredentialProcess, p.WebIdentityTokenFile, p.SSOSessionName, p.SSOStartURL, p.LoginSession) != ""
}

// quietProcess returns the credentials of a profile that gets them from a process, and
// nil for every other profile. The SDK alone would give the process the input and the
// error output of the service, which carry the messages of MCP and the log.
func quietProcess(cfg aws.Config, p *awsconfig.SharedConfig) aws.CredentialsProvider {
	switch {
	case p.Source != nil:
		cfg.Credentials = quietProcess(cfg, p.Source)
	case p.CredentialProcess != "" && !p.Credentials.HasKeys() && cmp.Or(p.SSOSessionName, p.SSOStartURL, p.LoginSession) == "":
		cfg.Credentials = processcreds.NewProviderCommand(processcreds.NewCommandBuilderFunc(func(ctx context.Context) (*exec.Cmd, error) {
			command, err := processcreds.DefaultNewCommandBuilder{Args: []string{p.CredentialProcess}}.NewCommand(ctx)
			if err == nil {
				command.Stdin, command.Stderr = nil, nil
			}
			return command, err
		}))
	default:
		return nil
	}
	if cfg.Credentials == nil || p.RoleARN == "" {
		return cfg.Credentials
	}
	cfg.BaseEndpoint = nil // The SDK too uses AWS_ENDPOINT_URL only for the model, not for a role.
	return stscreds.NewAssumeRoleProvider(sts.NewFromConfig(cfg), p.RoleARN, func(o *stscreds.AssumeRoleOptions) {
		o.RoleSessionName = p.RoleSessionName
		if p.RoleDurationSeconds != nil {
			o.Duration = max(*p.RoleDurationSeconds, stscreds.DefaultDuration)
		}
		if p.ExternalID != "" {
			o.ExternalID = &p.ExternalID
		}
	})
}

// identityClient is for requests to STS, SSO, a container or the instance metadata.
// The authorities in AWS_CA_BUNDLE replace those of the system, also for the model.
func identityClient() (*awshttp.BuildableClient, error) {
	choose := environmentProxy()
	client := awshttp.NewBuildableClient().WithTimeout(identityLimit).
		WithDialerOptions(func(d *net.Dialer) { d.Timeout = connectTimeout }).
		WithTransportOptions(func(t *http.Transport) {
			t.DisableKeepAlives = true
			t.Proxy = func(r *http.Request) (*url.URL, error) {
				if ofInstance(r.URL.Hostname()) {
					return nil, nil
				}
				return choose(r)
			}
		})
	file := os.Getenv("AWS_CA_BUNDLE")
	if file == "" {
		return client, nil
	}
	certificates, err := os.ReadFile(file) //nolint:gosec // The operator names the certificate file.
	authorities := x509.NewCertPool()
	if err != nil || !authorities.AppendCertsFromPEM(certificates) {
		return nil, &service.UpstreamError{Class: service.ErrUpstreamUnavailable, Reason: service.ReasonTLS, Err: errNoAuthorities}
	}
	return client.WithTransportOptions(func(t *http.Transport) { t.TLSClientConfig.RootCAs = authorities }), nil
}

// instanceNetwork has the IPv6 addresses of the metadata of instances and containers.
var instanceNetwork = netip.MustParsePrefix("fd00:ec2::/32")

// ofInstance reports whether only this machine can reach an address, so no proxy can.
func ofInstance(host string) bool {
	address, err := netip.ParseAddr(host)
	return err == nil && (address.IsLinkLocalUnicast() || instanceNetwork.Contains(address))
}

// metadataClient gets its client after the settings, which the client itself needs.
type metadataClient struct{ *imds.Client }

// quietCredentials hides why there are no credentials.
type quietCredentials struct{ provider aws.CredentialsProvider }

// Retrieve returns the credentials of the provider.
func (q quietCredentials) Retrieve(ctx context.Context) (aws.Credentials, error) {
	found, err := q.provider.Retrieve(ctx)
	if err != nil {
		return aws.Credentials{}, errNoCredentials
	}
	return found, nil
}
