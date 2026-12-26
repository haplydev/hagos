import { LuCircle, LuGitPullRequest, LuListChecks } from 'react-icons/lu';

import { api, useAction } from './api';
import { ago, webURL, type Step } from './model';
import { richText } from './richtext';
import { useHub, useUI } from './ui';

// The steps only you can do, which agents left for you (hagos todo). They
// stay when the agent is gone, until you tick them off.
export function Steps({ steps }: { steps: Step[] }) {
  return (
    <section id="steps">
      <h2 className="sectionTitle">
        <LuListChecks />
        Steps for you <span>{steps.length}</span>
      </h2>
      <div className="list card">
        {steps.map((s) => (
          <StepRow key={s.id} step={s} />
        ))}
      </div>
    </section>
  );
}

function StepRow({ step: s }: { step: Step }) {
  const { refresh } = useHub();
  const { ask, toast, fail } = useUI();
  const action = useAction(fail);
  const pr = webURL(s.pr);
  const number = /\/pull\/(\d+)$/.exec(pr ?? '')?.[1];

  async function tick() {
    const text = s.text.length > 200 ? `${s.text.slice(0, 200)}…` : s.text;
    if (
      !(await ask(
        s.before_merge
          ? 'Is this done? Then Hagos can merge the PR.'
          : 'Is this done?',
        text,
        'Yes, it is done',
      ))
    ) {
      return;
    }
    const r = await api(`api/todos/${s.id}/done`, {});
    toast(r.message);
    await refresh();
  }

  return (
    <div className="step row">
      <div className="fill">
        {s.before_merge ? (
          <span className="tag changes">Before the merge</span>
        ) : (
          s.path && <span className="tag">After the merge</span>
        )}
        <div className="planText">{richText(s.text)}</div>
        <small>
          {[s.repo, s.name, ago(s.created)].filter(Boolean).join(' · ')}
        </small>
        {pr && (
          <a
            className="link"
            href={pr}
            target="_blank"
            rel="noopener noreferrer"
          >
            <LuGitPullRequest />
            {number ? `PR #${number}` : 'PR'}
          </a>
        )}
      </div>
      <button
        className="icon"
        aria-label="Tick off this step"
        data-step={s.id}
        disabled={action.busy}
        onClick={() => action.run(tick)}
      >
        <LuCircle />
      </button>
    </div>
  );
}
