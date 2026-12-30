import { test } from 'node:test'
import assert from 'node:assert/strict'
import { PairSession, delivery } from '../src/lib/pair.ts'
for (const [failure,action,expected] of [
 ['candidate_unavailable: selection_unchanged', '', 'pair.failed'],
 ['stale_version: selection_unchanged', '', 'pair.changed'],
 ['wrong_token: selection_unchanged', '', 'pair.changed'],
 ['outcome_unknown', '', 'pair.unknown'],
 ['network lost', '', 'pair.unknown'],
 ['network lost', 'trial', 'pair.rollback'],
]) test(failure+action,async()=>{
 let reads=0,writes=0
 const p=new PairSession(async()=>({version:String(++reads),action,activeNodeID:reads===1?'a':'b'}),async()=>{writes++;throw new Error(failure)})
 await p.read()
 await p.send({action:'main',target:'c'})
 assert.equal(p.message,expected)
 assert.equal(p.state.activeNodeID,'b')
 assert.equal(writes,1)
 assert.equal(reads,2)
 assert.equal(p.token,'')
})
test('installation and a route are not delivery',()=>{
 for(const age of [1,201,9999]){
 const status={active:true,dataConfirmed:false,handshakeAgeSec:age}
 assert.equal(delivery(status,false),'pair.unverified')
 assert.equal(delivery(status,true),'pair.stale')
 }
})
test('only the initiator can act on its token',async()=>{
 let action=''
 const get=async()=>({action,version:'v'})
 const start=async()=>{action='trial';return {token:'mine'}}
 const p=new PairSession(get,start),other=new PairSession(get,start)
 await p.read()
 await p.send({action:'second',target:'n'})
 await other.read()
 assert.equal(p.token,'mine')
 assert.equal(other.token,'')
 action=''
 await p.read()
 assert.equal(p.token,'')
})
test('stale reads do not replace a newer snapshot', async()=>{
 let resolve
 const p=new PairSession(()=>new Promise(r=>resolve=r),()=>assert.fail())
 const first=p.read()
 const finish=resolve
 const next=p.read()
 resolve({version:'new',rules:[{exitNodeID:'a'}]})
 await next
 finish({version:'old'})
 await first
 assert.equal(p.state.version,'new')
 assert.equal(p.clean,false)
 assert.equal(p.pins('a').length,1)
})

import {network,preview,overlaps} from '../src/lib/network.ts'
test('final rule set partitions the removed prefix',()=>{
 const tunnel=value=>({value,target:'tunnel'})
 const direct=value=>({value,target:'direct'})
 const v='192.0.2.0/24', all=tunnel('0.0.0.0/0')
 assert.equal(preview(v,[all]).kind,'tunnel')
 assert.equal(preview(v,[all,direct('192.0.2.1/32')]).kind,'mixed')
 assert.equal(preview(v,[direct('192.0.0.0/8'),tunnel('192.0.2.4/32')]).kind,'direct')
 assert.equal(preview(v,[tunnel('192.0.2.0/25'),tunnel('192.0.2.128/25')]).kind,'tunnel')
 assert.equal(preview(v,[tunnel('192.0.2.0/25')]).kind,'mixed')
 assert.equal(preview('2001:db8::/32',[all]).kind,'direct')
 assert.equal(preview('2001:db8::/32',[tunnel('::/0'),direct('2001:db8::1/128')]).kind,'mixed')
 assert.equal(overlaps('192.0.2.42/32','192.0.2.41/32'),false)
 assert.equal(network('2001:db8::1/64').key,network('2001:db8::/64').key)
 assert.equal(network('192.0.2.1').value,'192.0.2.1/32')
 assert.throws(()=>network('300.4.3.2'))
})
test('confirmed exchange is specific to one fresh side',()=>{
 const base={active:true,dataConfirmed:true,handshakeAgeSec:179}
 assert.equal(delivery(base,false),'nodes.working')
 for(const d of [{active:false},{dataConfirmed:false},{handshakeAgeSec:180},{handshakeAgeSec:-1},{lastError:'failed'}])
  assert.notEqual(delivery({...base,...d},false),'nodes.working')
 assert.equal(delivery(base,true),'pair.stale')
})
test('pins include both families and exclude an adjacent direct address',()=>{
 const p=new PairSession()
 p.state={rules:[{exitNodeID:'a',value:'192.0.2.41/32',target:'tunnel'},{exitNodeID:'a',value:'2001:db8::41/128',target:'tunnel'},{target:'direct',value:'192.0.2.42/32'}]}
 assert.deepEqual(p.pins('a').map(x=>x.value),['192.0.2.41/32','2001:db8::41/128'])
 assert.deepEqual(p.exceptions('a',1),[])
})
test('no removal in the selected pair, protected saved nodes link to rules',async()=>{
 const {readFileSync}=await import('node:fs')
 const s=readFileSync('src/views/Nodes.vue','utf8')
 const cards=s.split('<section class="cards">')[1].split('</section>')[0]
 assert.ok(!cards.split('<div class="actions" v-if="!dual">')[0].includes('remove(row.node.id)'))
 const saved=s.split('class="saved">')[1].split('</article>')[0]
 assert.match(saved,/new Set\(pins\(row.node.id\).map/)
 assert.match(saved,/locked \|\| !!pins\(row.node.id\).length/)
 assert.ok(saved.includes('to="/routes"'))
})
import {familyVerdict} from '../src/lib/pair.ts'
import {devicesSaid} from '../src/lib/egress.ts'
test('IPv6 needs a profile reason and matching blocked path',()=>{
 const row={node:{id:'a',name:'A'},status:{active:true,ipv6Unavailable:true}}
 const rule={id:'6',kind:'subnet',target:'tunnel',value:'::/0',state:'blocked',reason:'outsideConnection',paths:[{via:'blocked'}]}
 const st={rules:[rule],connection:{nodeId:'a',state:'up'}}
 const probe={rule,via:'blocked'}
 assert.equal(familyVerdict(row,rule,probe),'closed')
 assert.equal(devicesSaid(st,'up',row).key,'pair.v6')
 for(const via of ['connection','direct']){
  assert.equal(familyVerdict(row,rule,{...probe,via,connection:'b'}),'alarm')
  assert.equal(devicesSaid({...st,rules:[{...rule,paths:[{via}]}]},'up',row).type,'error')
 }
 assert.equal(familyVerdict(row,rule,{...probe,rule:{id:'other'}}),'unknown')
 assert.equal(devicesSaid(st,'up').type,'error')
 assert.equal(devicesSaid(st,'up',{...row,node:{id:'b'}}).type,'error')
 assert.equal(devicesSaid({...st,rules:[{...rule,reason:'connectionDown'}]},'up',row).type,'error')
 assert.equal(devicesSaid(st,'up',{...row,status:{active:true}}).type,'error')
})

test('recovery revisions preserve a decision, not a conflicting edit',async()=>{
 const initial={version:'1',activeNodeID:'a',secondNodeID:'b',action:'connecting',live:['a',''],fault:'exit unavailable',draft:[],rules:[]}
 let state=initial,writes=[]
 const p=new PairSession(async()=>state,async req=>{
  writes.push(req.version)
  if(writes.length===1)throw Error('busy_connecting')
  if(writes.length===2)throw Error('stale_version')
  return {}
 })
 await p.read()
 const confirmed=p.selection
 const req={action:'apply',activeNodeID:'a',rules:[]}
 await p.confirm(req,confirmed)
 assert.equal(p.message,'plan.retryPair')
 assert.deepEqual(writes,['1'])
 state={...state,action:'',version:'2'}
 await p.confirm(req,confirmed)
 assert.equal(p.message,'plan.retryPair')
 assert.deepEqual(writes,['1','2'])
 state={...state,version:'3'}
 await p.confirm(req,confirmed)
 assert.equal(p.message,'')
 for(const field of [{action:'trial'},{rules:[{note:'edit'}]},{draft:[{}]},{secondNodeID:'c'},{activeNodeID:'c'}]){
  state={...initial,...field,version:'new'}
  await p.confirm(req,confirmed)
  assert.equal(p.message,'pair.changed')
 }
 assert.deepEqual(writes,['1','2','3'])
})
test('unavailable exit does not age healthy neighbor',async()=>{
 const p=new PairSession(async()=>({version:'v',secondNodeID:'b',action:'connecting',live:['a',''],fault:'exit unavailable'}),async()=>{throw Error('pending_draft')})
 await p.read()
 const good={node:{id:'a'},status:{active:true,dataConfirmed:true,handshakeAgeSec:5}}
 assert.equal(p.badge(good),'nodes.working')
 assert.equal(p.badge({...good,node:{id:'b'}}),'routes.stateBlocked')
 assert.equal(p.badge(good,true),'pair.stale')
 await p.send({action:'apply'})
 assert.equal(p.message,'plan.resolve')
})
test('a remaining default covers just its own family, direct exceptions win',()=>{
 const p=new PairSession()
 for(const v6 of [true,false]){
  const rule={id:'a',value:v6?'::/0':'0.0.0.0/0',target:'tunnel'}
  p.state={rules:[rule]}
  assert.equal(p.fallback(v6),false)
  assert.equal(p.fallback(!v6),true)
 }
 const r={id:'b',exitNodeID:'b',target:'tunnel',value:'2001:db8::/32'}
 const rows=[r,{...r,value:'::/0',exitNodeID:'a'},{...r,value:'2001:db8::2/128',target:'direct'}]
 assert.deepEqual(preview('2001:db8::1',rows),{kind:'tunnel',exits:['b']})
 assert.equal(preview('2001:db8::2',rows).kind,'direct')
 assert.equal(preview(r.value,rows).kind,'mixed')
 const row={node:{id:'b'},status:{active:true,ipv6Unavailable:true}}
 const probe={rule:r,via:'blocked'}
 assert.equal(familyVerdict(row,r,probe),'closed')
 assert.equal(familyVerdict({...row,node:{id:'a'}},r,probe),'unknown')
})

test('emergency recovery reads first, never retries a write and checks the full saved list',async()=>{
 const {readFileSync}=await import('node:fs')
 const view=readFileSync('src/views/Routes.vue','utf8')
 const script=name=>view.match(new RegExp('async function '+name+'\\(\\) \\{[\\s\\S]*?\\n\\}'))[0]
 let writes=0,reads=0,refreshes=0
 const uncertain={},working={},actionError={},recovery={},session={stale:true}
 const initial={protection:true,connection:{nodeId:'a'},rules:[{id:'one',note:'home'}]}
 let status=initial
 const api={
  routesStatus:async()=>{reads++; if (!status) throw Error('offline');return status},
  applyRoutes:async()=>{writes++;throw Error('response lost')},
 }
 const {readGuard,applyNow}=Function('uncertain','ApiError','api','working','actionError','recovery','session','load','t','words',
  script('readGuard')+'\n'+script('applyNow')+'\nreturn {readGuard,applyNow}'
 )(uncertain,class ApiError extends Error{},api,working,actionError,recovery,session,async()=>refreshes++,x=>x,e=>e.message)
 recovery.value=await readGuard()
 assert.ok(recovery.value)
 assert.equal(writes,0)
 for(status of [null,{...initial,protection:false},{...initial,connection:{nodeId:'b'}},{...initial,rules:[{id:'one',note:'new'}]}]){
  await applyNow()
  assert.equal(writes,0)
 }
 status=initial
 await applyNow()
 assert.equal(reads,6)
 assert.equal(writes,1)
 assert.equal(refreshes,5)
 assert.equal(actionError.value,'')
 assert.equal(uncertain.value,true)
 assert.match(view,/v-else-if="loaded && session.stale"[\s\S]*?v-if="recovery"[\s\S]*?@click="applyNow"[\s\S]*?<section v-else class="vb-rr">/)
})
test('temporary failed read keeps the pair and an edited draft requires a new decision',async()=>{
 let value={secondNodeID:'b',draft:[{id:'r',note:'old'}],version:'1'}
 let writes=0
 const p=new PairSession(async()=>{if(!value)throw Error('offline');return value},async()=>{writes++;return {}})
 await p.read()
 const decision=p.selection
 value=null
 await p.read()
 assert.equal(p.stale,true)
 assert.equal(p.state.secondNodeID,'b')
 value={secondNodeID:'b',draft:[{id:'r',note:'new'}],version:'2'}
 await p.read()
 await p.confirm({action:'apply'},decision)
 assert.equal(writes,0)
 assert.equal(p.message,'pair.changed')
})
test('coverage follows each side, family and availability',()=>{
 const p=new PairSession()
 const row={node:{id:'b'},status:{restoring:true}}
 const rule=value=>({target:'tunnel',value})
 p.stale=false
 p.state={activeNodeID:'a',secondNodeID:'b',live:['a',''],rules:[rule('::/0'),rule('0.0.0.0/0')]}
 assert.equal(p.coverage(row,0,'all'),'all')
 row.status.ipv6Unavailable=true
 assert.equal(p.coverage(row,0,'all'),'all, IPv6, all, IPv4')
 p.state.rules[0].exitNodeID='b'
 assert.equal(p.coverage(row,1,'all'),'all, IPv6')
 assert.equal(p.coverage({node:{id:'a'}},0,'all'),'all, IPv4')
 assert.equal(p.badge(row),'pair.retrying')
 row.status.lastError='server not responding'
 assert.equal(p.badge(row),'pair.silent')
 assert.equal(p.badge(row,true),'pair.stale')
})
test('diagnostic changes are not a competing edit; preflight remains strict',async()=>{
 const {readFileSync}=await import('node:fs')
 const view=readFileSync('src/views/Routes.vue','utf8')
 const code=view.slice(view.indexOf('function content('),view.indexOf('const uncertain')).replace(': string','').replace(': RuleStatus','')
 const content=Function(code+';return content')()
 const key=fields=>JSON.stringify(['a',[{id:'one',value:'::/0',target:'tunnel',...fields}]])
 assert.equal(content(key({})),content(key({state:'blocked',reason:'failed'})))
 for(const fields of [{note:'changed'},{exitNodeID:'b'},{target:'direct'}])
  assert.notEqual(content(key({})),content(key(fields)))
 assert.match(view,/key !== \(await readGuard\(\)\)/)
 assert.match(view,/!got.protection && !got.unapplied && !got.error && !got.applyError/)
})
test('the rules view refreshes even on an unchanged pair version and rejects late reads',async()=>{
 const {readFileSync}=await import('node:fs')
 const view=readFileSync('src/views/PairRules.vue','utf8')
 const script=view.slice(view.indexOf('let reading ='),view.indexOf('const sides =')).replace(': number','').replace(': Promise<boolean>','').replace(': number','').replace(': Promise<boolean>','')
 let refresh,resolve
 const nodes={value:[]},unread={value:true},p={value:{version:'v'}}
 const api={listNodes:()=>new Promise(r=>resolve=r)}
 const watch=(source,cb,options)=>{ assert.equal(source,p);assert.ok(options.immediate);refresh=cb }
 Function('nodes','unread','api','p','watch',script)(nodes,unread,api,p,watch)
 const old=refresh(),late=resolve
 const current=refresh()
 resolve([{node:{id:'b'},status:{restoring:true}}])
 await current
 late([{node:{id:'b'},status:{active:true}}])
 await old
 assert.equal(nodes.value[0].status.restoring,true)
 api.listNodes=async()=>{throw Error('offline')}
 await refresh()
 assert.ok(unread.value)
 api.listNodes=async()=>[{node:{id:'b'},status:{active:true}}]
 await refresh()
 assert.equal(unread.value,false)
 assert.equal(nodes.value[0].status.active,true)
 assert.match(view,/watch\(\[\(\) => p.value.version, \(\) => session.stale\], invalidate/)
 assert.match(view,/request !== checking \|\| value !== address.value/)
})
test('outside coverage is qualified for a family with narrower tunnel rules only',()=>{
 const s=new PairSession()
 s.state={rules:[{value:'2001:db8::/32',target:'tunnel'},{value:'192.0.2.1/32',target:'direct'}]}
 assert.equal(s.directLabel(true),'plan.restDirect')
 assert.equal(s.directLabel(false),'plan.defaultDirect')
})
test('manual recovery read clears the stale edit notice but preserves a real refusal',async()=>{
 const {readFileSync}=await import('node:fs')
 const view=readFileSync('src/views/Routes.vue','utf8')
 const script=view.match(/async function reread\(\) \{[\s\S]*?\n\}/)[0]
 const error={value:'plan.savedChanged'}
 let reads=0
 const retry=Function('actionError','t','load',script+';return reread')(error,x=>x,async()=>reads++)
 await retry()
 assert.equal(error.value,'')
 error.value='routes.bannerActionTitle'
 await retry()
 assert.equal(error.value,'routes.bannerActionTitle')
 assert.equal(reads,2)
})
test('a probe overtaken by a poll follows the latest read and reports invalidation',async()=>{
 const {readFileSync}=await import('node:fs')
 const view=readFileSync('src/views/PairRules.vue','utf8')
 const part=(a,b)=>view.slice(view.indexOf(a),view.indexOf(b))
 const body=part('let reading =','// A new read').replace(': number','').replace(': Promise<boolean>','')+
  part('let checking =','watch([')+part('async function check(value:', '</script>').replace(': string','')
 const reads=[],responses=[]
 const api={listNodes:()=>new Promise(r=>reads.push(r)),command:()=>new Promise(r=>responses.push(r))}
 const result={},error={},nodes={},unread={},address={}
 const {check,refreshNodes,invalidate}=Function('api','result','error','nodes','unread','address','p','session','t',
  body+';return {check,refreshNodes,invalidate}')(api,result,error,nodes,unread,address,{value:{version:'v'}},{stale:false},x=>x)
 assert.match(view,/unread===undefined/)
 const first=check('a'),poll=refreshNodes()
 responses.shift()({probe:'A'})
 reads.shift()(['old'])
 reads.shift()(['new'])
 await Promise.all([first,poll])
 assert.deepEqual(nodes.value,['new'])
 assert.equal(result.value,'A')
 const slow=check('a'),fast=check('b')
 reads.shift()(['old']);reads.shift()(['new'])
 responses[1]({probe:'B'});await fast
 responses.shift()({probe:'A'});await slow;responses.shift()
 assert.equal(result.value,'B')
 const changed=check('c')
 invalidate()
 reads.shift()([]);responses.shift()({probe:'C'});await changed
 assert.equal(result.value,undefined)
 assert.equal(error.value,'routes.probeFailed')
 const failed=check('d')
 reads.shift()(null);responses.shift()({probe:'D'});await failed
 assert.equal(unread.value,true)
 assert.equal(error.value,'routes.probeFailed')
})

test('DNS refusals distinguish confirmed selection and do not replay writes',async()=>{
 for(const action of ['apply','second','main']){
  for(const [cause,key] of [
   ['cannot resolve Endpoint: selection_unchanged','pair.dnsSame'],
   ['cannot resolve Endpoint','pair.dns'],
   ['candidate_unavailable: selection_unchanged','pair.failed'],
   ['unknown_node: selection_unchanged','pair.review'],
   ['outcome_unknown','pair.unknown'],
   ['stale_version: selection_unchanged','pair.changed'],
  ]){
   let reads=0,writes=0
   const s=new PairSession(async()=>({version:String(++reads)}),async()=>{
    writes++;throw Error(cause)
   })
   await s.read()
   await s.send({action})
   assert.equal(s.message,key)
   assert.equal(writes,1)
   assert.equal(reads,2)
  }
 }
})

test('Nodes reveals the outcome of each user attempt, never an ordinary refresh',async()=>{
 const {readFileSync}=await import('node:fs')
 const view=readFileSync('src/views/Nodes.vue','utf8')
 const body=view.slice(view.indexOf('function reveal('),view.indexOf('async function submit('))
 const {stripTypeScriptTypes}=await import('node:module')
 let shown=0
 const feedback={value:{scrollIntoView:()=>shown++}},session={message:''}
 const watch=(source,notify,opts)=>{
  assert.equal(opts.flush,'post')
  for(const key of ['pair.dnsSame','','pair.dnsSame','','pair.unknown','','pair.changed']){
   const old=source()
   session.message=key
   notify(source(),old)
  }
  assert.equal(shown,4)
  notify('pair.switching','')
  notify('','pair.switching')
  notify('pair.changed','pair.rollback')
  assert.equal(shown,4)
 }
 Function('feedback','session','watch',stripTypeScriptTypes(body))(feedback,session,watch)
 assert.doesNotMatch(view.slice(view.indexOf('let revision =')),/then\(reveal\)|scrollIntoView/)
 assert.match(view,/ref="feedback"[^>]+scroll-margin-top:80px/)
})

test('trial reveal belongs to entry and user replacement, not polling or decisions',async()=>{
 const {readFileSync}=await import('node:fs')
 const {stripTypeScriptTypes}=await import('node:module')
 const s=readFileSync('src/views/Nodes.vue','utf8')
 const body=s.slice(s.indexOf('async function revealTrial'),s.indexOf('const feedback ='))+
  s.slice(s.indexOf('async function submit('),s.indexOf('let revision ='))
 let calls=0,ticks=0
 const confirmation={value:{scrollIntoView:()=>calls++}}
 const session={token:'trial',message:'',send:async()=>{}}
 const submit=Function('confirmation','session','nextTick','choice','notice','pair','dual','selected','refresh','version',
  stripTypeScriptTypes(body)+';return submit')(confirmation,session,async()=>ticks++,{}, {},{value:{version:'v'}},{value:true},{value:[]},async()=>{},'v')
 for(const action of ['main','second'])await submit(action)
 assert.equal(calls,2)
 for(const action of ['apply','keep','undo'])await submit(action)
 session.token=''
 session.message='pair.failed'
 await submit('main')
 assert.equal(calls,2)
 session.message='pair.rollback'
 await submit('second')
 assert.equal(calls,3)
 assert.equal(ticks,3)
 assert.match(s,/onMounted\(\(\) => \{\s*refresh\(\).then\(revealTrial\)/)
 assert.doesNotMatch(s.slice(s.indexOf('timer = setInterval'),s.indexOf('onUnmounted(()')), /revealTrial/)
 assert.match(s,/ref="confirmation"[^>]+scroll-margin-top:80px[^>]+trial && !session.stale/)
})
