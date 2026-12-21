"""Check the signatures that a Hagos device build will actually use."""

import argparse
from pathlib import Path
import plistlib
import subprocess
import tempfile
from xml.parsers.expat import ExpatError

TEAM = "E898QEXY2Z"
APP = "dev.hagos.ios"
GROUP = f"{TEAM}.{APP}.notifications"
SHARING = f"{TEAM}.{APP}.sharing"


def run(*args):
    return subprocess.run(args, check=True, capture_output=True, timeout=30).stdout


def signed_target(bundle, identifier, environment=None):
    if not bundle.is_dir():
        raise ValueError(f"Missing {bundle.name}")
    try:
        run(
            "/usr/bin/codesign",
            "--verify",
            "--strict",
            "-R=anchor apple generic",
            bundle,
        )
        data = run("/usr/bin/codesign", "-d", "--entitlements", "-", "--xml", bundle)
        entitlements = plistlib.loads(data)
        info = plistlib.loads((bundle / "Info.plist").read_bytes())
    except (
        OSError,
        subprocess.SubprocessError,
        plistlib.InvalidFileException,
        ExpatError,
    ) as error:
        raise ValueError(
            f"Could not verify {bundle.name}. Check the signature and Info.plist."
        ) from error
    if not isinstance(info, dict) or info.get("CFBundleIdentifier") != identifier:
        raise ValueError(f"{bundle.name} must have bundle ID {identifier}")
    if (
        not isinstance(entitlements, dict)
        or entitlements.get("com.apple.developer.team-identifier") != TEAM
        or entitlements.get("application-identifier") != f"{TEAM}.{identifier}"
    ):
        raise ValueError(f"Check the signed application identifier for {bundle.name}")
    if environment and entitlements.get("aps-environment") != environment:
        raise ValueError(
            f"Expected aps-environment={environment} on {bundle.name}. Check the profile and HAGOS_APNS."
        )
    # PushSecret.save doesn't specify an access group. The first one wins.
    groups = entitlements.get("keychain-access-groups")
    expected = {
        APP: [GROUP, SHARING],
        APP + ".notify": [GROUP],
        APP + ".share": [SHARING],
    }
    if groups != expected[identifier]:
        raise ValueError(f"{bundle.name} has incorrect Keychain groups or order")
    return info


def verify_app(app, environment):
    app_info = signed_target(app, APP, environment)
    if app_info.get("HagosShareGroup") != SHARING:
        raise ValueError("HagosShareGroup must match the shared hub list Keychain group")
    share = signed_target(app / "PlugIns/HagosShare.appex", APP + ".share")
    extension = share.get("NSExtension")
    if (
        not isinstance(extension, dict)
        or extension.get("NSExtensionPointIdentifier") != "com.apple.share-services"
        or extension.get("NSExtensionPrincipalClass") != "HagosShare.ShareViewController"
    ):
        raise ValueError("HagosShare must be a share extension")

    info = signed_target(app / "PlugIns/HagosNotify.appex", APP + ".notify")
    extension = info.get("NSExtension")
    if (
        not isinstance(extension, dict)
        or extension.get("NSExtensionPointIdentifier")
        != "com.apple.usernotifications.service"
        or extension.get("NSExtensionPrincipalClass")
        != "HagosNotify.NotificationService"
    ):
        raise ValueError("HagosNotify must be a notification service extension")


def verify(path, environment):
    if path.suffix == ".xcarchive":
        verify_app(path / "Products/Applications/Hagos.app", environment)
    elif path.suffix == ".app":
        verify_app(path, environment)
    elif path.suffix == ".ipa":
        with tempfile.TemporaryDirectory() as directory:
            try:
                run("/usr/bin/ditto", "-x", "-k", path, directory)
            except (OSError, subprocess.SubprocessError) as error:
                raise ValueError(
                    "Could not unpack the IPA. Check the path and export."
                ) from error
            verify_app(Path(directory) / "Payload/Hagos.app", environment)
    else:
        raise ValueError("Provide a signed Hagos.app, .xcarchive or .ipa")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("environment", choices=("development", "production"))
    parser.add_argument("builds", type=Path, nargs="+")
    args = parser.parse_args()
    for build in args.builds:
        try:
            verify(build.resolve(), args.environment)
        except ValueError as error:
            parser.exit(1, f"APNs signing check failed for {build.name}. {error}\n")
        print(
            f"{build.name} passed. APNs {args.environment}, HagosNotify, HagosShare and Keychain groups verified."
        )
