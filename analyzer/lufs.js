/* Loudness (LUFS) for the live analyzer, after ITU-R BS.1770 / EBU R128.
   One file, three uses: audio worklet (filters the sound and reports its power ten times a second),
   page script (Loud turns that power into the loudness numbers), and Node (for the test). */
(function(root){
'use strict';

// The two "K-weighting" filters, worked out for any sample rate.
function kCoef(fs){
  var f0=1681.974450955533,G=3.999843853973347,Q=0.7071752369554196;
  var K=Math.tan(Math.PI*f0/fs),Vh=Math.pow(10,G/20),Vb=Math.pow(Vh,0.4996667741545416),a0=1+K/Q+K*K;
  var s1={b:[(Vh+Vb*K/Q+K*K)/a0,2*(K*K-Vh)/a0,(Vh-Vb*K/Q+K*K)/a0],a:[1,2*(K*K-1)/a0,(1-K/Q+K*K)/a0]};
  f0=38.13547087602444;Q=0.5003270373238773;K=Math.tan(Math.PI*f0/fs);a0=1+K/Q+K*K;
  var s2={b:[1,-2,1],a:[1,2*(K*K-1)/a0,(1-K/Q+K*K)/a0]};
  return [s1,s2];
}

// Filters one channel and adds up its power.
function Chan(fs){this.c=kCoef(fs);this.z0=0;this.z1=0;this.z2=0;this.z3=0;this.sum=0;this.pk=0;}
Chan.prototype.feed=function(x,from,to){
  var p=this.c[0],q=this.c[1],b0=p.b[0],b1=p.b[1],b2=p.b[2],a1=p.a[1],a2=p.a[2],d1=q.a[1],d2=q.a[2];
  var z0=this.z0,z1=this.z1,z2=this.z2,z3=this.z3,sum=this.sum,pk=this.pk;
  for(var i=from;i<to;i++){
    var s=x[i],a=s<0?-s:s;if(a>pk)pk=a;
    var y=b0*s+z0;z0=b1*s-a1*y+z1;z1=b2*s-a2*y;
    var w=y+z2;z2=-2*y-d1*w+z3;z3=y-d2*w;
    sum+=w*w;
  }
  this.z0=z0;this.z1=z1;this.z2=z2;this.z3=z3;this.sum=sum;this.pk=pk;
};

// Cuts the sound into 100 ms blocks; emit({p:[power per channel],pk:[peak per channel]}) for each.
function Blocks(fs,emit){this.n=Math.round(fs/10);this.have=0;this.ch=[new Chan(fs),new Chan(fs)];this.emit=emit;}
Blocks.prototype.push=function(chans,len){
  var at=0;
  while(at<len){
    var take=Math.min(len-at,this.n-this.have);
    for(var c=0;c<2;c++)if(chans[c])this.ch[c].feed(chans[c],at,at+take);
    at+=take;this.have+=take;
    if(this.have===this.n){
      var a=this.ch[0],b=this.ch[1];
      this.emit({p:[a.sum/this.n,b.sum/this.n],pk:[a.pk,b.pk]});
      a.sum=b.sum=0;a.pk=b.pk=0;this.have=0;
    }
  }
};

function toLufs(p){return p>0?-0.691+10*Math.log10(p):-200;}
var ABS=Math.pow(10,(-70+0.691)/10), LO=-70, BINS=800; // loudness histogram, 0.1 steps from -70 to +10

// Turns 100 ms block powers into the three loudness numbers.
function Loud(){this.reset();}
Loud.prototype.reset=function(){this.q=[];this.cnt=new Float64Array(BINS);this.pow=new Float64Array(BINS);this.gated=0;this.momentary=-200;this.short=-200;this.peak=0;};
Loud.prototype.add=function(p,pk){
  var q=this.q;q.push(p);if(q.length>30)q.shift();
  if(pk>this.peak)this.peak=pk;
  var n=q.length,s=0,i;
  for(i=0;i<n;i++)s+=q[i];
  this.short=n>=30?toLufs(s/30):-200;           // last 3 seconds
  if(n>=4){
    var m=(q[n-1]+q[n-2]+q[n-3]+q[n-4])/4;      // last 0.4 seconds
    this.momentary=toLufs(m);
    if(m>ABS){var k=Math.min(BINS-1,Math.max(0,Math.floor((toLufs(m)-LO)*10)));this.cnt[k]++;this.pow[k]+=m;this.gated++;}
  }
};
// Whole-run loudness: quiet gaps are left out, the way YouTube and broadcasters measure it.
Loud.prototype.integrated=function(){
  var c=0,s=0,k;for(k=0;k<BINS;k++){c+=this.cnt[k];s+=this.pow[k];}
  if(!c)return -200;
  var rel=toLufs(s/c)-10,c2=0,s2=0;
  for(k=Math.max(0,Math.ceil((rel-LO)*10));k<BINS;k++){c2+=this.cnt[k];s2+=this.pow[k];}
  return c2?toLufs(s2/c2):-200;
};
Loud.prototype.seconds=function(){return this.gated/10;};

if(typeof registerProcessor==='function'){
  registerProcessor('lufs',class extends AudioWorkletProcessor{
    constructor(){super();var port=this.port;this.blocks=new Blocks(sampleRate,function(m){port.postMessage(m);});}
    process(inputs){var ch=inputs[0];if(ch&&ch.length)this.blocks.push(ch,ch[0].length);return true;}
  });
}
var api={kCoef:kCoef,Chan:Chan,Blocks:Blocks,Loud:Loud,toLufs:toLufs};
if(typeof module!=='undefined'&&module.exports)module.exports=api;else if(root)root.Lufs=api;
})(typeof globalThis!=='undefined'?globalThis:this);
