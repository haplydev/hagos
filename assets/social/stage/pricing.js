// The three designs (pricing.css), each with the plan its agent would write.

const table = `<div class="design table"><h3>Pick a plan</h3><table>
  <thead><tr><td></td><th>Free<small>$0</small></th><th class="best">Team<small>$8</small></th><th>Company<small>$14</small></th></tr></thead>
  <tbody>
    <tr><td>Projects</td><td>3</td><td class="best">No limit</td><td>No limit</td></tr>
    <tr><td>Guests</td><td class="no">–</td><td class="best">✓</td><td>✓</td></tr>
    <tr><td>History</td><td>7 days</td><td class="best">1 year</td><td>Always</td></tr>
    <tr><td>Own domain</td><td class="no">–</td><td class="best">✓</td><td>✓</td></tr>
    <tr><td>Single sign-on</td><td class="no">–</td><td class="best no">–</td><td>✓</td></tr>
    <tr><td></td><td><button class="plain">Start</button></td><td class="best"><button>Try it</button></td><td><button class="plain">Try it</button></td></tr>
  </tbody></table></div>`;

const cards = `<div class="design cards" style="position:relative"><h3>One price. No surprises.</h3>
  <div class="toggle"><span>Monthly</span><span>Yearly</span></div>
  <div class="row3">
    <div class="plan">Free<span class="price">$0</span><small>for you</small><button>Start</button></div>
    <div class="plan best">Team<span class="price" data-year="$6">$8</span><small>per person</small><button>Try it free</button></div>
    <div class="plan">Company<span class="price" data-year="$11">$14</span><small>per person</small><button>Try it</button></div>
  </div></div>`;

const team = `<div class="design team"><h3>How many are you?</h3>
  <div class="n"><b>12</b> people</div><div class="track"></div>
  <div class="sum"><span>You pay<br><b>$96</b> a month</span><button>Try it free</button></div></div>`;

export const designs = [
  { plan: 'One table with all plans', html: table },
  { plan: 'Three cards, one price', html: cards },
  { plan: 'Ask for the team size first', html: team },
];
