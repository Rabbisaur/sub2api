const vals = (kind,n) => Array.from({length:n},(_,i)=>`lab-${kind}-${String.fromCharCode(65+i)}`);
export const machines=vals('machine',3), projects=vals('project',3), sessions=vals('session',4), callers=vals('caller',3);
export const secret='sk-SYNTHETIC-only-for-i100';
export const markers=[...machines,...projects,...sessions,...callers,secret];
// Enumerated test vectors, not a second implementation of claim resolution.
// Keys: 0 GPT unbound; 1 listed; 2 machine only; 3 Anthropic unbound.
export function clientKeyBody(key) {
  if (!/^sk-[0-9a-f]{64}$/.test(key)) throw Error('unexpected fixture key format');
  return key.slice(3);
}
export function vector(n,keys) {
  const [a,b,c]=machines, [x,y,z]=callers;
  const full={machine:a,project:projects[n%3],session:sessions[n%4],caller:x};
  const asserted='asserted', missing='missing', bound='key_bound';
  const normal=[bound,asserted,asserted,'allowlisted'];
  const empty=[missing,missing,missing,missing];
  // [key, sent, expected labels, expected trust, state, optional conflict evidence]
  switch(n) {
    case 4: return [1,{...full,machine:c},full,['conflict',...normal.slice(1)],'complete',{claimed_machine:c}];
    case 5: return [1,{...full,caller:y},{...full,caller:y},[...normal.slice(0,3),'conflict'],'complete'];
    case 6: return [2,{caller:z},{machine:b,caller:z},[bound,missing,missing,asserted],'partial'];
    case 7: return [3,null,{},empty,'unlabelled'];
    case 8: return [1,'v=2; machine='+c,{machine:a},[bound,missing,missing,missing],'invalid',{reason:'invalid_version'}];
    case 9: return [3,'v=1; project='+secret,{},empty,'invalid',{reason:'invalid_value'}];
    case 10: return [2,null,{machine:b},[bound,missing,missing,missing],'partial'];
    case 11: return [3,{...full,machine:c,caller:y},{...full,machine:c,caller:y},Array(4).fill(asserted),'complete'];
    case 12: return [1,{machine:a,project:full.project,caller:x},{machine:a,project:full.project,caller:x},
      [bound,asserted,missing,'allowlisted'],'partial'];
    case 27: return [3,'v=1; session='+clientKeyBody(keys[3].key),{},empty,'invalid',{reason:'invalid_value'}];
    case 25: case 26: return [1,full,{},null,'historic_gap'];
    default: return [1,full,full,normal,'complete'];
  }
}
