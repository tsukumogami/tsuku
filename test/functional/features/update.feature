Feature: Update
  Update a tool to the latest version.

  Background:
    Given a clean tsuku environment

  Scenario: Update with no arguments
    When I run "tsuku update"
    Then the exit code is not 0

  Scenario: Update a tool that is not installed
    When I run "tsuku update nonexistent-tool-xyz-12345"
    Then the exit code is 1
    And the error output contains "not installed"

  Scenario: Update --all with no tools installed
    When I run "tsuku update --all"
    Then the exit code is 0
    And the output contains "No tools installed"

  Scenario: Update --all and tool name are mutually exclusive
    When I run "tsuku update somtool --all"
    Then the exit code is not 0
    And the error output contains "mutually exclusive"

  Scenario: Update --all help text
    When I run "tsuku update --help"
    Then the exit code is 0
    And the output contains "--all"

  Scenario: Update with no arguments shows usage
    When I run "tsuku update"
    Then the exit code is not 0

  # The recipe has no version source, so none of this needs a network.
  Scenario: A tool whose recipe moved to another source isn't updated
    When I create home file "recipes/movedtool.toml" with content:
      """
      [metadata]
      name = "movedtool"
      description = "made up"
      homepage = "https://example.com"

      [[steps]]
      action = "download"
      url = "https://example.com/movedtool-{version}"

      [[steps]]
      action = "install_binaries"
      binaries = ["bin/movedtool"]

      [verify]
      command = "movedtool --version"
      """
    And I create home file "tools/movedtool-1.0.0/bin/movedtool" with content:
      """
      #!/bin/sh
      """
    And I create home file "state.json" with content:
      """
      {
        "installed": {
          "movedtool": {
            "active_version": "1.0.0",
            "is_explicit": true,
            "versions": {
              "1.0.0": {
                "requested": "",
                "plan": {
                  "version": "1.0.0",
                  "steps": [{"action": "gem_exec", "params": {"gem": "movedtool"}}]
                }
              }
            }
          }
        }
      }
      """
    And I run "tsuku update movedtool --dry-run"
    Then the exit code is 17
    And the error output contains "from RubyGems (movedtool)"
    When I run "tsuku update movedtool"
    Then the exit code is 17
    And the error output contains "movedtool now comes from a different source and wasn't updated."
    And the error output contains "from example.com"
    And the error output contains "To switch, run: tsuku install movedtool"
    And the file "state.json" contains "1.0.0"
    When I run "tsuku update --all"
    Then the exit code is 0
    And the output contains "waiting for your decision 1"
    When I run "tsuku outdated"
    Then the exit code is 0
    And the output contains "movedtool now comes from a different source"
