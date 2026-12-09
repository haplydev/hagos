// The Hagos extension for pi. Hagos keeps it in ~/.pi/agent/extensions
// (from pi-extension/hagos.ts in the Hagos repo), up to date with the
// Hagos build. It has no imports, so it loads in any pi build.
//
// /destroy runs `hagos destroy` in the session's folder, so the user can
// destroy the worktree without a turn of the model. Hagos starts the
// removal and returns at once; about 8 seconds later it closes the Herdr
// workspace, and this session with it.

// The flags /destroy passes on to hagos destroy. A name is not taken:
// /destroy is for the worktree the session runs in.
const flags = new Set(["--force", "--keep-branch", "--dry-run", "-n"]);

const usage = "Usage: /destroy [--force] [--keep-branch] [--dry-run]";

export default function (pi: any) {
	// Hagos sets it for the agents it starts (startAgent in main.go).
	if (!process.env.HAGOS_WORKTREE && !process.env.AGENTCTL_WORKTREE) return; // AGENTCTL_: started before the rename

	pi.registerCommand("destroy", {
		description: "Destroy this Hagos worktree (hagos destroy), without asking the model",
		handler: async (input: string, ctx: any) => {
			const args = (input ?? "").split(/\s+/).filter(Boolean);
			const bad = args.filter((a) => !flags.has(a));
			if (bad.length > 0) {
				ctx.ui.notify(`Unknown: ${bad.join(" ")}\n${usage}`, "error");
				return;
			}
			try {
				const out = await pi.exec("hagos", ["destroy", ...args], { cwd: ctx.cwd, timeout: 60_000 });
				let text = [out.stdout, out.stderr].map((s: string) => s.trim()).filter(Boolean).join("\n");
				if (out.code !== 0 && !args.includes("--force") && /would be lost/.test(text)) {
					text += "\nTo destroy it anyway: /destroy --force";
				}
				if (!text) text = out.code === 0 ? "Done." : `hagos destroy failed (exit ${out.code}).`;
				ctx.ui.notify(text, out.code === 0 ? "info" : "error");
			} catch (err) {
				ctx.ui.notify(`Could not run hagos destroy: ${err instanceof Error ? err.message : String(err)}`, "error");
			}
		},
	});
}
