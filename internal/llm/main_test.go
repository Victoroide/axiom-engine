package llm

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	// The BAML runtime loads its native library during package initialization,
	// before TestMain runs. Without a verified local library it may download one,
	// and the download client keeps an idle HTTP/2 connection open for 90 seconds,
	// which the leak check would report as a failure of this package.
	if os.Getenv("BAML_LIBRARY_PATH") == "" || os.Getenv("BAML_LIBRARY_DISABLE_DOWNLOAD") != "true" {
		fmt.Fprintln(os.Stderr, "internal/llm tests need the verified native library: run make test, or set BAML_LIBRARY_PATH to the library from make native-baml and BAML_LIBRARY_DISABLE_DOWNLOAD=true")
		os.Exit(1)
	}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "BOUNDARY_") {
			if err := os.Unsetenv(key); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
	}
	// No test reads the AWS files of the person who runs it.
	for _, key := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		if err := os.Setenv(key, os.DevNull); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if err := os.Setenv(key, "127.0.0.1,localhost,::1"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("github.com/gofiber/fiber/v3/internal/memory.(*Storage).gc"),
		goleak.IgnoreTopFunction("github.com/gofiber/utils/v2.StartTimeStampUpdater.func1"),
		goleak.IgnoreAnyFunction("github.com/valyala/fasthttp.updateServerDate.func1"),
		goleak.IgnoreAnyFunction("github.com/valyala/fasthttp.(*workerPool).Start.func2"),
	)
}
