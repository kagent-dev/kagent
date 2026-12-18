from importlib.metadata import requires, version

import pytest
from packaging.requirements import Requirement


@pytest.mark.parametrize(
    ("sdk", "dependency", "vulnerable"),
    [
        ("kagent-core", "pyasn1", "0.6.4"),
        ("kagent-adk", "joserfc", "1.7.5"),
        ("kagent-adk", "mako", "1.4.1"),
        ("kagent-adk", "pygments", "2.19.2"),
    ],
)
def test_sdk_metadata_excludes_vulnerable_dependencies(sdk, dependency, vulnerable):
    # PyPI installers see Requires-Dist, even when the workspace lockfile already selects a safe version.
    requirements = [Requirement(entry) for entry in requires(sdk) or ()]
    bounds = [req.specifier for req in requirements if req.name.lower() == dependency and req.marker is None]

    assert bounds, f"{sdk} must require {dependency} without extras"
    assert any(vulnerable not in spec for spec in bounds), f"{sdk} still allows {dependency}=={vulnerable}"
    assert all(version(dependency) in spec for spec in bounds)
