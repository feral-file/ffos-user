#!/usr/bin/env python3
"""Canonical wire schema, envelope major 1 (negotiated versions 1 and 2). Regenerate/check without runtime dependencies."""
import argparse
import json
from pathlib import Path

def obj(properties=None, required=()):
    return {'type':'object','properties':properties or {},'required':list(required),'additionalProperties':False}

def text(limit=4096):
    return {'type':'string','maxLength':limit,'description':f'Wire limit is {limit} UTF-8 bytes, additionally enforced by peers.'}

def number(low, high, integer=False):
    return {'type':'integer' if integer else 'number','minimum':low,'maximum':high}

def enum(*values):
    return {'enum':list(values)}

def ref(name):
    return {'$ref':'#/$defs/'+name}

def nullable(value):
    return {'anyOf':[value,{'type':'null'}]}

identifier={**text(64),'minLength':1}
# The playlist caps (include/ff/json.hpp, feral-file/feral-file#3597 step 3):
# items per playlist, its compact JSON size, and the frame around it.
max_items=10000
max_playlist_bytes=16*1024*1024
max_frame_bytes=24*1024*1024
boolean={'type':'boolean'}
uint={'type':'integer','minimum':0,'maximum':18446744073709551615}
empty=obj()
context=enum('curated','personal')
settings=obj({
    'scaling':enum('fit','fill','stretch','auto'),'framing':enum('artwork','fit','fill'),
    'tombstone':enum('on','off','timed'),'transitionMs':number(0,5000),
    'durationSeconds':nullable({'type':'number','exclusiveMinimum':0,'maximum':86400000}),
    'margin':number(0,86400000),'background':{'type':'string','pattern':'^#[0-9a-fA-F]{6}$'},
    'rotation':enum(0,90,180,270),'volume':number(0,1),'muted':boolean})
policy=obj({'version':{'const':1},'showMatureContent':boolean,'strictPersonal':boolean,'blockUnratedCurated':boolean},
           ('version','showMatureContent','strictPersonal','blockUnratedCurated'))
display={'type':'object','properties':{'scaling':enum('fit','fill','stretch','auto'),
    'margin':{'anyOf':[number(0,16384),{'type':'string','maxLength':96,'description':'One to four nonnegative CSS lengths, parsed and range-checked by the host.'}]},
    'background':text(64),'autoplay':boolean,'loop':boolean,'imageRendering':enum('auto','pixelated'),'userOverrides':{'anyOf':[boolean,{'type':'object','additionalProperties':boolean}]}},'additionalProperties':True}
item={'type':'object','required':['source'],'properties':{'source':{**text(16384),'pattern':'^(https?://|data:|ipfs://|onchfs://|(?:file://)?/home/feralfile/artworks/)'},
    **{key:text() for key in ('id','title','slug','license','ref','refHash')},'mimeType':text(256),'duration':{'type':'number','minimum':0},
    'contentRating':{'type':'string'},'contentReasons':{'type':'array','items':{'type':'string'}},'display':ref('display'),
    'inlineManifest':{'type':'object'},'resolvedManifest':{'type':'object'},'override':{'type':'object'},'metadata':{'type':'object'}},
    'additionalProperties':True,'description':'DP-1 document with extensions preserved; admission limit 64 KiB per item.'}
playlist={'type':'object','required':['items'],'properties':{'items':{'type':'array','maxItems':max_items,'items':ref('item')},
    **{key:text() for key in ('id','title','curator','dpVersion','slug','created')},'defaults':{'type':'object'}},'additionalProperties':True,'description':'DP-1 document, at most 1 MiB encoded.'}
inputs=[]
for kind,properties,required in [
    ('move',{**{key:number(-16384,16384) for key in ('x','y','dx','dy')},'referenceWidth':number(1,16384)},()),
    ('button',{'button':number(1,3,True),'clicks':number(1,3,True),'down':boolean},('down',)),
    ('wheel',{key:number(-32768,32768,True) for key in ('dx','dy')},()),
    ('key',{'usage':number(1,255,True),'down':boolean},('usage','down')),
    ('text',{'text':{**text(4096),'minLength':1}},('text',)),('releaseAll',{},())]:
    inputs.append(obj({'kind':{'const':kind},'occurrence':identifier,**properties},('kind','occurrence',*required)))

inputs[0]['allOf']=[{'if':{'required':['referenceWidth']},'then':{'not':{'anyOf':[{'required':['x']},{'required':['y']}]}}}]

methods={
    'hello':obj({'client':identifier,'versions':{'type':'array','minItems':1,'maxItems':16,'items':number(1,65535,True)}},('client','versions')),
    **{name:empty for name in ('state.get','health.get','state.subscribe','artworkPermissions.get','policy.get','history.list','playback.refresh','playback.stop','playback.cancel')},
    'history.resolve':obj({'recordId':identifier},('recordId',)),
    'playlist.get':obj({'digest':identifier},('digest',)),
    'playback.replace':obj({'playlist':ref('playlist'),'index':number(0,max_items,True),'context':context,'playlistUrl':text(16384),'boot':boolean,'onlyIfNoPlaylist':boolean,'activationTimes':{'type':'array','maxItems':max_items,'items':nullable({'type':'integer'})}},('playlist',)),
    'playback.update':obj({'items':{'type':'array','maxItems':max_items,'items':ref('item')},'context':context,'retireBlockedCurrent':boolean,'activationTimes':{'type':'array','maxItems':max_items,'items':nullable({'type':'integer'})}},('items',)),
    'playback.select':obj({'index':number(0,max_items,True)},('index',)),
    'playback.pause':obj({'paused':boolean},('paused',)),
    'playback.sleep':obj({'sleeping':boolean},('sleeping',)),
    'playback.mode':obj({'loop':enum('none','playlist','one'),'shuffle':boolean}),
    'media.seek':obj({'occurrence':identifier,'seconds':number(0,86400000)},('occurrence','seconds')),
    'presentation.set':obj({'occurrence':identifier,'display':obj({'scaling':display['properties']['scaling'],'margin':display['properties']['margin'],'background':settings['properties']['background']})},('occurrence','display')),
    'artworkCache.clear':obj(),'artworkPermissions.set':ref('artworkPermissions'),'settings.set':ref('settings'),'policy.set':ref('policy'),
    'display.rejected':obj(),
    'health.set':{**obj({'thermal':boolean,'serviceFailure':boolean}),'minProperties':1},
    'connectivity.set':obj({'online':boolean,'sources':obj({'bundleRoot':text(4096),'gateways':{'type':'array','maxItems':16,'items':text(4096),'description':'Ordered IPFS gateway origins: gatewayHosts CID paths go to the first; a refused content-addressed work is loaded again on the next.'},'userAgent':text(1024),'gatewayHosts':{'type':'array','maxItems':1024,'items':text(253)}},('bundleRoot',))},('online',)),
    'overlay.set':obj({'owner':enum('setup','pairing','recovery','offline_cache'),'state':identifier,'fields':{'type':'object','additionalProperties':True}},('owner','state')),
    'offlineCapture.set':{'oneOf':[obj({'stop':{'const':True}},('stop',)),obj({'item':ref('item'),'current':{'type':'integer','minimum':1,'maximum':max_items},'total':{'type':'integer','minimum':1,'maximum':max_items},'afterOccurrence':identifier},('item','current','total'))]},
    'input.dispatch':{'oneOf':inputs},
}
setup_fields=obj({**{k:text(2048) for k in ('reason','ssid','password','portal_url','url','device_name','version')},'client_attached':boolean,'passive':boolean,'progress':{'type':'number'}})
setup_fields['properties']['password']=text(128)
offline_cache_fields=obj({'title':text(2048),'reason':text(2048),'current':{'type':'integer','minimum':1,'maximum':max_items},'total':{'type':'integer','minimum':1,'maximum':max_items}})
methods['overlay.set']['allOf']=[
    {'if':{'properties':{'owner':{'const':'setup'}}},'then':{'properties':{
     'state':enum('softap_qr','joining','join_failed','updating','claim_qr','ready','hidden','scanning','finalizing','factory_reset','connecting','setup_error'),'fields':setup_fields}}},
    {'if':{'properties':{'owner':{'const':'offline_cache'}}},'then':{'properties':{
     'state':enum('downloading','hidden'),'fields':offline_cache_fields}}},
]

for name in ('schedule.set','boot.set'):
    properties={'playlist':ref('playlist'),'context':context,'atMs':{'type':'integer','minimum':1},'clear':boolean,'index':number(0,max_items,True),'playlistUrl':text(16384),'activationTimes':{'type':'array','maxItems':max_items,'items':nullable({'type':'integer'})}}
    value=obj(properties)
    value['allOf']=[{'if':{'properties':{'clear':{'const':True}},'required':['clear']},'else':{'required':['playlist']+(['atMs'] if name=='schedule.set' else [])}}]
    methods[name]=value

policy_display={**display,'properties':{**display['properties'],'userOverrides':boolean,
    'overridePermissions':{'type':'object','additionalProperties':boolean}},'required':['userOverrides']}
work=obj({'title':text(65536),'artists':text(65536),'showExhibition':boolean,
          'duration':{'type':'number','minimum':0},'display':policy_display},
         ('title','artists','showExhibition','duration','display'))
original=obj({'id':text(),'sha256':{'type':'string','pattern':'^[0-9a-f]{64}$'},
              'verification':enum('valid','invalid','unsigned','unchecked')},('id','sha256','verification'))
plan=obj({'version':{'const':1},'original':original,'exhibition':text(16*1024*1024),'qrUrl':text(512),
          'items':{'type':'array','maxItems':max_items,'items':work}},('version','exhibition','qrUrl','items'))
for name in ('playback.replace','playback.update','schedule.set','boot.set'):
    methods[name]['properties']['playbackPlan']=ref('playbackPlan')

request=obj({'v':{'const':1},'id':identifier,'method':{'type':'string','enum':list(methods)},'params':{'type':'object'},
    'instance':identifier,'generation':uint,'ifRevision':uint,'deadlineMs':{'type':'integer'},'key':identifier},('v','id','method'))
queries=('state.get','health.get','state.subscribe','artworkPermissions.get','policy.get','history.list','history.resolve','playlist.get')
request['allOf']=[
    {'if':{'properties':{'method':{'not':{'const':'hello'}}}},'then':{'required':['deadlineMs']}},
    {'if':{'properties':{'method':{'not':enum('hello',*queries)}}},'then':{'required':['instance','generation','key']}},
]
request['oneOf']=[{'properties':{'method':{'const':name},'params':params},
                  'required':['params'] if params.get('required') or name in ('input.dispatch','policy.set','schedule.set','boot.set') else []}
                 for name,params in methods.items()]
occurrence=obj({'id':identifier,'castId':identifier,'generation':uint,'index':number(0,max_items-1,True),'item':ref('item'),'display':ref('display'),'displayRevision':uint,
    'stage':enum('loading','committed','presented','failed'),'error':{'type':'string'},'navigationCommitted':boolean,
    'context':context,'exhibition':text(),'curator':text()},('id','generation','index','item','display','stage','navigationCommitted'))
snapshot=obj({'instance':identifier,'generation':uint,'revision':uint,'host':enum('responsive'),
    'renderer':enum('absent','loading','committed','presented','failed'),
    'selected':nullable(ref('occurrence')),'presented':nullable(ref('occurrence')),
    'composition':nullable(obj({'occurrence':identifier,'revision':uint,'displayRevision':uint,'display':ref('display')},('occurrence','revision','displayRevision','display'))),
    'playlist':nullable(ref('playlist')),'playlistUrl':{'type':'string'},'presentedPlaylist':nullable(ref('playlist')),'presentedPlaylistUrl':{'type':'string'},
    'playlistRef':nullable(ref('playlistRef')),'presentedPlaylistRef':nullable(ref('playlistRef')),
    'stopped':boolean,'sleeping':boolean,'paused':boolean,'mediaPaused':boolean,'loop':enum('none','playlist','one'),'shuffle':boolean,'order':{'type':'array','maxItems':max_items,'items':{'type':'integer','minimum':0}},
    'artworkPermissions':ref('artworkPermissions'),'online':boolean,'context':context,'settings':ref('settings'),'overlay':nullable({'type':'object'}),'media':nullable({'type':'object'}),
    'liveObserved':nullable(obj({'occurrence':identifier,'source':text(),'entry':text(),'incomplete':{'type':'boolean'},'resources':{'type':'array','maxItems':512,'items':obj({'url':text(),'method':enum('GET','HEAD','OPTIONS'),'status':number(200,399,True),'redirectTo':text(),'mimeType':text(),'headers':{'type':'object','additionalProperties':text()}},('url','method','status'))}},('occurrence','source','resources'))),
    'schedule':nullable({'type':'object'}),'scheduleOutcome':nullable(ref('scheduleOutcome')),'recovery':ref('recovery'),
    'pendingUpdate':nullable(obj({'id':identifier,'itemCount':number(0,max_items,True)},('id','itemCount'))),
    'updateOutcome':nullable(obj({'id':identifier,'outcome':enum('deferred','applied','failed'),'contentBlocked':boolean},('id','outcome','contentBlocked'))),
    'presentationFailure':nullable(obj({'occurrence':identifier,'generation':uint,'error':{'type':'string'}},('occurrence','generation','error'))),
    'storage':obj({'health':enum('available','write_failed'),'error':{'type':'string'}},('health','error'))},
    ('instance','generation','revision','host','renderer','selected','presented','settings','storage'))
# A snapshot carries its playlists (negotiated version 1) or names them
# (version 2), never a mix. schedule and waitingSource stay untyped objects.
documents,references=('playlist','presentedPlaylist'),('playlistRef','presentedPlaylistRef')
def carries(present,absent):
    return {'required':list(present),'not':{'anyOf':[{'required':[name]} for name in absent]}}
snapshot['oneOf']=[carries(documents,references),carries(references,documents)]
# Readers tolerate additive snapshot fields within a major version.
snapshot['additionalProperties']=True
response=obj({'v':{'const':1},'id':nullable(identifier),'result':{},'error':obj({'code':identifier,'message':{'type':'string'}},('code','message'))},('v','id'))
response['oneOf']=[{'required':['result'],'not':{'required':['error']}},{'required':['error'],'not':{'required':['result']}}]
event=obj({'v':{'const':1},'event':{'const':'state'},'previous':uint,'cursor':uint,'snapshot':ref('snapshot')},('v','event','previous','cursor','snapshot'))
receipt=obj({'outcome':enum('accepted','applied'),'generation':uint,'revision':uint,'occurrence':nullable(identifier),'updateId':identifier,'acceptedCompositionRevision':uint},('outcome',))
hello=obj({'version':enum(1,2),'instance':identifier,'maxFrameBytes':{'const':max_frame_bytes},
    'limits':{**obj({'playlistItems':{'const':max_items},'playlistBytes':{'const':max_playlist_bytes}},('playlistItems','playlistBytes')),
              'description':'The largest playlist the host casts. A caller enforces and advertises these.'},
    'receiptWindow':{'const':1024},'capabilities':{'type':'array','items':{'type':'string'}},'snapshot':ref('snapshot')},
    ('version','instance','maxFrameBytes','limits','receiptWindow','capabilities','snapshot'))
# A version 2 hello names its playlists. A version 1 hello carries them while
# the reply fits the 4 MiB frame a released version 1 peer reads, and names
# them past that (README.md, "playlist admission limits"): either form.
hello['allOf']=[{'if':{'properties':{'version':{'const':2}}},'then':{'properties':{'snapshot':{'required':list(references)}}}}]
playlist_ref=obj({'digest':{'type':'string','pattern':'^[0-9a-f]{64}$'},'id':text(),'itemCount':number(0,max_items,True),'bytes':number(1,max_playlist_bytes,True)},('digest','id','itemCount','bytes'))
playlist_document=obj({'digest':{'type':'string','pattern':'^[0-9a-f]{64}$'},'playlist':ref('playlist')},('digest','playlist'))
subscription=obj({'snapshot':ref('snapshot'),'cursor':uint},('snapshot','cursor'))
record={'type':'object','properties':{'recordId':identifier,'castId':identifier,'index':number(0,max_items-1,True),'playedAtMs':{'type':'integer'},'item':ref('item'),'context':context,'defaults':{'type':'object'}},
    'required':['recordId','playedAtMs','item','context'],'additionalProperties':True}
history=obj({'records':{'type':'array','maxItems':100,'items':ref('record')},'incomplete':boolean,'activeOccurrence':nullable(identifier)},
    ('records','incomplete','activeOccurrence'))
schedule_outcome=obj({'id':identifier,'atMs':uint,'executedAtMs':uint,'instance':identifier,'generation':uint,
    'outcome':enum('applied','failed'),'error':obj({'code':identifier,'message':text()},('code','message'))},
    ('id','atMs','executedAtMs','instance','generation','outcome'))
schedule_outcome['allOf']=[{'if':{'properties':{'outcome':{'const':'failed'}}},'then':{'required':['error']}}]
recovery=obj({'attempt':number(0,3,True),'limit':{'const':3},'pending':boolean,'exhausted':boolean,
    'lastError':{'type':'string'},'failedOccurrence':{'type':'string'},'retryDelayMs':enum(0,1000,2000,4000)},
    ('attempt','limit','pending','exhausted','lastError','failedOccurrence','retryDelayMs'))
schema={'$schema':'https://json-schema.org/draft/2020-12/schema','$id':'urn:feral-file:player-protocol:1',
    'title':'Feral File native player local protocol, envelope major 1',
    'description':'Framing, UTF-8 byte/depth limits, duplicate-key rejection, deadlines, live identity and transition rules are specified in README.md and enforced by peers. JSON Schema integer accepts integral decimal lexemes; the wire additionally requires integer JSON lexemes for integer fields.',
    'oneOf':[ref('request'),ref('response'),ref('event')],
    '$defs':{'playbackPlan':plan,'request':request,'response':response,'event':event,'snapshot':snapshot,'occurrence':occurrence,
             'artworkPermissions':obj({name:boolean for name in ('autoplay','localNetwork','geolocation','camera','microphone','notifications')} | {'cache':obj({'maxAgeDays':number(1,36500,True),'maxBytes':number(1,1<<50,True)})}),'settings':settings,'policy':policy,'display':display,'playlist':playlist,'playlistRef':playlist_ref,'playlistDocument':playlist_document,'item':item,
             'receipt':receipt,'hello':hello,'subscription':subscription,'record':record,'history':history,'scheduleOutcome':schedule_outcome,'recovery':recovery}}

parser=argparse.ArgumentParser();parser.add_argument('--check',action='store_true');args=parser.parse_args()
path=Path(__file__).with_name('schema.json');encoded=json.dumps(schema,indent=2)+'\n'
if args.check:
    if path.read_text()!=encoded: raise SystemExit('schema.json differs from canonical generator')
else: path.write_text(encoded)
print('Protocol schema is current')
