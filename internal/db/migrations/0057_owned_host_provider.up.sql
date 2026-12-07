-- A host an account owns is never an Azure VM of repose's: rows minted by
-- `repose-admin hosts add --owner` before I-1746 said 'azure' (ENG-173).
update hosts set provider = 'metal' where owner_account_id is not null and provider = 'azure';
