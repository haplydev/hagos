"""From ios/, run python3 -B -m unittest test_verify_apns."""

from pathlib import Path
import plistlib
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import verify_apns as apns


class SigningTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.archive = Path(temp.name) / "Hagos build.xcarchive"
        self.app = self.archive / "Products/Applications/Hagos.app"
        self.service = self.app / "PlugIns/HagosNotify.appex"
        self.service.mkdir(parents=True)
        self.share = self.app / "PlugIns/HagosShare.appex"
        self.share.mkdir()
        self.signatures = {}
        for bundle, identifier in [
            (self.app, apns.APP),
            (self.service, apns.APP + ".notify"),
            (self.share, apns.APP + ".share"),
        ]:
            info = {"CFBundleIdentifier": identifier}
            if bundle == self.app:
                info["HagosShareGroup"] = apns.SHARING
            if bundle == self.share:
                info["NSExtension"] = {
                    "NSExtensionPointIdentifier": "com.apple.share-services",
                    "NSExtensionPrincipalClass": "HagosShare.ShareViewController",
                }
            if bundle == self.service:
                info["NSExtension"] = {
                    "NSExtensionPointIdentifier": "com.apple.usernotifications.service",
                    "NSExtensionPrincipalClass": "HagosNotify.NotificationService",
                }
            (bundle / "Info.plist").write_bytes(
                plistlib.dumps(info, fmt=plistlib.FMT_BINARY)
            )
            self.signatures[bundle] = {
                "application-identifier": f"{apns.TEAM}.{identifier}",
                "com.apple.developer.team-identifier": apns.TEAM,
                "keychain-access-groups": [apns.GROUP],
            }
        self.signatures[self.app]["keychain-access-groups"].append(apns.SHARING)
        self.signatures[self.share]["keychain-access-groups"] = [apns.SHARING]
        self.signatures[self.app]["aps-environment"] = "production"
        codesign = patch.object(apns, "run", side_effect=self.codesign)
        codesign.start()
        self.addCleanup(codesign.stop)

    def codesign(self, program, *args):
        self.assertEqual(program, "/usr/bin/codesign")
        if args[0] == "-d":
            return plistlib.dumps(self.signatures[args[-1]])
        self.assertEqual(args[0], "--verify")

    def test_environment(self):
        apns.verify(self.archive, "production")
        self.signatures[self.app]["aps-environment"] = "development"
        apns.verify(self.app, "development")
        with self.assertRaisesRegex(ValueError, "aps-environment=production"):
            apns.verify(self.archive, "production")
        del self.signatures[self.app]["aps-environment"]
        with self.assertRaisesRegex(ValueError, "aps-environment=development"):
            apns.verify(self.app, "development")

    def test_wrong_default_group(self):
        for bundle in self.signatures:
            with self.subTest(bundle=bundle.name):
                saved = self.signatures[bundle]["keychain-access-groups"]
                self.signatures[bundle]["keychain-access-groups"] = [
                    "private",
                    apns.GROUP,
                ]
                with self.assertRaisesRegex(ValueError, bundle.name + ".*Keychain"):
                    apns.verify(self.archive, "production")
                self.signatures[bundle]["keychain-access-groups"] = saved

    def test_share_is_isolated(self):
        self.signatures[self.share]["keychain-access-groups"].append(apns.GROUP)
        with self.assertRaisesRegex(ValueError, "HagosShare.*Keychain"):
            apns.verify(self.app, "production")

        self.share.rename(self.app / "HagosShare.appex")
        with self.assertRaisesRegex(ValueError, "Missing HagosShare"):
            apns.verify(self.app, "production")

    def test_extension(self):
        self.signatures[self.service]["application-identifier"] = "other"
        with self.assertRaisesRegex(ValueError, "application identifier"):
            apns.verify(self.archive, "production")
        self.service.rename(self.app / "HagosNotify.appex")
        with self.assertRaisesRegex(ValueError, "Missing HagosNotify"):
            apns.verify(self.archive, "production")

    def test_unsigned(self):
        with patch.object(
            apns, "run", side_effect=subprocess.CalledProcessError(1, "codesign")
        ):
            with self.assertRaisesRegex(ValueError, "signature"):
                apns.verify(self.app, "production")

    def test_export_is_removed_on_failure(self):
        with patch.object(apns, "run") as unpack:
            with self.assertRaisesRegex(ValueError, "Missing Hagos.app"):
                apns.verify(Path("Hagos.ipa"), "production")
            self.assertFalse(Path(unpack.call_args.args[-1]).exists())
