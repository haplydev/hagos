package phone

import "testing"

// callStub is a phone with a microphone, and a hub that has one call.
const callStub = `<script>
window.hub = {ready:{on:true,media:"webrtc",left:300}, posts:[], state:{status:"live",seconds:65,lines:[]}, code:200};
window.track = {stopped:false, enabled:true, stop(){this.stopped=true}};
Object.defineProperty(navigator, "mediaDevices", {value:{getUserMedia: async () => {
  if (hub.denied) throw new DOMException("no", "NotAllowedError");
  return {getTracks:()=>[track]};
}}});
window.RTCPeerConnection = class {
  iceGatheringState = "complete";
  constructor(){ window.peer = this; }
  addTrack(){ this.sends = true; }
  createDataChannel(name){ this.channel = name; }
  async createOffer(){ return {type:"offer", sdp:"v=0 offer"}; }
  async setLocalDescription(d){ this.localDescription = d; }
  async setRemoteDescription(d){ this.remote = d; }
  close(){ this.closed = true; }
};
window.fetch = async (path, init) => {
  const json = (body, status=200) => new Response(typeof body === "string" ? body : JSON.stringify(body), {status});
  if (init?.method === "POST") {
    hub.posts.push([path, init.body]);
    return json(path === "api/call" ? {id:"c1", answer:{type:"webrtc", sdp:"v=0 answer"}} : {});
  }
  if (path === "api/call") return json(hub.ready);
  return hub.code === 200 ? json(hub.state) : json("gone", hub.code);
};
</script>`

func TestCallPage(t *testing.T) {
	t.Parallel()
	testBrowserPage(t, "../../phone/call.html", callStub, mobileHelpers+`
    await until(()=>!$("#call").disabled,"the button");
    check($("#status").textContent.includes("300 minutes left"),"minutes");

    hub.state.lines=[{from:"you",text:"Hei <b>du</b>"},{from:"hagos",text:"Hei!"},{from:"did",text:"Sent to fix: go on"}];
    await click("#call");
    await until(()=>$("#lines").children.length===3,"lines");
    check(hub.posts[0][0]==="api/call" && JSON.parse(hub.posts[0][1]).sdp==="v=0 offer","offer");
    check(peer.sends && peer.channel && peer.remote.sdp==="v=0 answer","the sound is not connected");
    check(!$("#lines b") && $("#lines .you").textContent==="Hei <b>du</b>","what was said is HTML");
    check($("#status").textContent==="Listening 1:05",$("#status").textContent);

    await click("#mute");
    check(!track.enabled && $("#mute").textContent==="Unmute","mute");

    // Hang up: the microphone stops, and the hub knows.
    await click("#call");
    check(track.stopped && peer.closed,"the microphone is still on");
    check(hub.posts.at(-1)[0]==="api/call/c1/hangup","hangup");
    check($("#call").textContent==="Call" && $("#mute").hidden,"buttons");

    // The hub ends it, and says why.
    track.stopped=false;
    await click("#call");
    await until(()=>$("#status").textContent.startsWith("Listening"),"the second call");
    hub.state={...hub.state,status:"ended",why:"nobody said anything for 2 minutes"};
    await wait(1500);
    check(track.stopped && $("#problem").textContent.includes("nobody said anything"),"the end: "+$("#problem").textContent);

    // The hub started again and does not know the call.
    track.stopped=false; hub.code=404;
    await click("#call");
    await until(()=>track.stopped,"a call the hub forgot");

    // The hub is gone: nobody holds the limits.
    track.stopped=false; hub.code=502;
    await click("#call");
    await wait(5000);
    check(!track.stopped,"hung up too soon");
    await wait(13000);
    check(track.stopped && $("#problem").textContent.includes("does not answer"),"a hub that is gone");

    hub.denied=true;
    await click("#call");
    await until(()=>$("#problem").textContent.includes("microphone is off"),"no microphone");
    check(!hub.posts.slice(-1)[0][0].endsWith("api/call"),"called with no microphone");
`+mobileEnd)
}

func TestCallPageNotReady(t *testing.T) {
	t.Parallel()
	testBrowserPage(t, "../../phone/call.html", callStub+`<script>hub.ready={on:false,why:"Add a key"}</script>`, mobileHelpers+`
    await until(()=>$("#problem").textContent==="Add a key","the reason");
    check($("#call").disabled,"the button is on");
`+mobileEnd)
}
