/* Plays the sound jamix sends into the page's audio graph, so the analyzers can look at it.
   Nothing here is sent to the speakers. */
registerProcessor('feed',class extends AudioWorkletProcessor{
  constructor(o){
    super();
    var n=o.processorOptions.channels,self=this;
    this.size=sampleRate*2;this.buf=[];for(var c=0;c<n;c++)this.buf.push(new Float32Array(this.size));
    this.w=0;this.r=0;this.fill=0;this.play=false;
    this.port.onmessage=function(e){
      var d=e.data,len=d[0].length,size=self.size,c,i;
      if(len>size)return;
      if(self.fill+len>size){var drop=self.fill+len-size;self.r=(self.r+drop)%size;self.fill-=drop;}
      for(c=0;c<self.buf.length;c++){var b=self.buf[c],x=d[c],w=self.w;for(i=0;i<len;i++){b[w]=x[i];if(++w===size)w=0;}}
      self.w=(self.w+len)%size;self.fill+=len;
      // fallen behind (the tab was in the background): skip ahead to stay live
      if(self.fill>sampleRate*0.7){var keep=Math.round(sampleRate*0.15);self.r=(self.w-keep+size)%size;self.fill=keep;}
    };
  }
  process(_,outputs){
    var out=outputs[0],len=out[0].length,size=this.size;
    if(!this.play){if(this.fill<sampleRate*0.12)return true;this.play=true;}
    if(this.fill<len){this.play=false;return true;}
    for(var c=0;c<out.length&&c<this.buf.length;c++){var b=this.buf[c],o=out[c],r=this.r;for(var i=0;i<len;i++){o[i]=b[r];if(++r===size)r=0;}}
    this.r=(this.r+len)%size;this.fill-=len;
    return true;
  }
});
