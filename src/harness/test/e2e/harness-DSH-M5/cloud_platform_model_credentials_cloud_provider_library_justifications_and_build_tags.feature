@story-harness:DSH-M5 @phase-cloud-platform-model-credentials @stage-cloud-provider-library-justifications-and-build-tags @setup-inline
Feature: Cloud provider library justifications and build tags (harness:DSH-M5 Stage 4.1)
  The cloud credential and signing modules link only under the build tags
  dsh_bedrock, dsh_vertex and dsh_azure (D-M5-3): the tagged dsh builds compile, the
  untagged (release) build lists no cloud vendor path, and every cloud module a
  go.mod under src/ requires is a chosen row of its docs/harness/libs record before
  it is imported (M5-C-3), which tools/harness-gate modcheck enforces.

  # proof: service:go-toolchain; deps: the lane's Go toolchain
  Scenario: Tagged builds compile, default excludes them
    Given the repository at HEAD
    And the cloud vendors of the gate's modcheck registry, tagged "dsh_bedrock,dsh_vertex,dsh_azure"
    When "go build -tags dsh_bedrock,dsh_vertex,dsh_azure ./cmd/dsh" and the untagged build run
    Then both builds succeed
    And the tagged binary records the build tags "dsh_bedrock,dsh_vertex,dsh_azure"
    And the untagged binary records no cloud build tag
    And "go list -deps ./cmd/dsh" of the untagged build lists no cloud vendor path for "windows", "linux" and "darwin" with CGO_ENABLED=0 and 1
    And the same vendor-path check flags a list holding "github.com/aws/aws-sdk-go-v2/aws", "golang.org/x/oauth2/google" and "github.com/AzureAD/microsoft-authentication-library-for-go/apps/confidential"

  # proof: service:repo-files; deps: lane checkout
  Scenario: Library justifications precede import
    Given the committed "docs/harness/libs" records and go.mod files
    When modcheck runs on the checkout
    Then modcheck passes
    And every cloud module a go.mod under src/ requires is a chosen row of its vendor's record
    And modcheck passes on a fixture copy of the checkout
    And modcheck fails on a fixture copy whose "src/harness/go.mod" adds "github.com/aws/aws-sdk-go-v2/service/bedrockruntime" without a justification, naming it and "M5-C-3"

  # proof: service:repo-files; deps: lane checkout -- fixture copies of the checkout's module files and records
  Scenario Outline: A cloud module without a chosen row fails modcheck
    Given the committed "docs/harness/libs" records and go.mod files
    When a fixture copy's "<gomod>" requires "<module>" as "<mark>"
    And modcheck runs on the fixture
    Then modcheck fails naming "<module>", "<vendor>" and "M5-C-3"

    Examples:
      | gomod                  | module                                              | mark     | vendor |
      | src/harness/go.mod     | github.com/aws/aws-sdk-go-v2/service/bedrockruntime | direct   | AWS    |
      | src/harness/go.mod     | cloud.google.com/go/auth                            | direct   | Google |
      | src/go/test/e2e/go.mod | google.golang.org/api                               | indirect | Google |
      | src/harness/go.mod     | github.com/Azure/azure-sdk-for-go/sdk/ai/azopenai   | indirect | Azure  |

  # proof: service:repo-files; deps: lane checkout -- fixture copies of the checkout's module files and records
  Scenario Outline: A look-alike of a cloud prefix is not a cloud module
    Given the committed "docs/harness/libs" records and go.mod files
    When a fixture copy's "src/harness/go.mod" requires "<module>" as "direct"
    And modcheck runs on the fixture
    Then modcheck passes on the fixture

    Examples:
      | module                                         |
      | github.com/awslabs/aws-lambda-go-api-proxy     |
      | github.com/Azure-Samples/azure-search-openai   |
      | github.com/google/go-cmp                       |

  # proof: service:repo-files; deps: lane checkout -- fixture copies of the checkout's module files and records
  Scenario: A chosen cloud module passes only while its record exists
    Given the committed "docs/harness/libs" records and go.mod files
    When a fixture copy's "src/harness/go.mod" requires "github.com/aws/aws-sdk-go-v2/config" as "direct"
    And modcheck runs on the fixture
    Then modcheck passes on the fixture
    When the fixture's "docs/harness/libs/aws-sdk-go-v2.md" is removed
    And modcheck runs on the fixture
    Then modcheck fails naming "github.com/aws/aws-sdk-go-v2/config", "AWS" and "does not exist"
